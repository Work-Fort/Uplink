// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/Work-Fort/Uplink/internal/domain"
)

const (
	dispatchEvery = time.Second
	dispatchBatch = 10
	// A call of a provider ends well before its lease does, so that no other
	// worker ever makes one for the same submission meanwhile.
	providerTimeout = time.Minute
	dispatchLease   = 5 * time.Minute
	retryFirst      = 30 * time.Second
	retryMax        = time.Hour
	// maxWait is how long a submission may wait in the queue.
	maxWait = 48 * time.Hour
	// windowMargin keeps repeats away from the end of the provider's window.
	windowMargin = 10 * time.Minute
)

// Dispatcher sends what is in the outbox.
type Dispatcher struct {
	submissions domain.SubmissionStore
	auth        Authority
	adapters    domain.ProviderRegistry
	secrets     domain.SecretResolver
	objects     domain.ObjectStore
	html        domain.HTMLReader
	now         func() time.Time
	wake        chan struct{}
}

// NewDispatcher returns a Dispatcher.
func NewDispatcher(submissions domain.SubmissionStore, auth Authority, adapters domain.ProviderRegistry, secrets domain.SecretResolver, objects domain.ObjectStore, html domain.HTMLReader, now func() time.Time) *Dispatcher {
	return &Dispatcher{submissions, auth, adapters, secrets, orMissing(objects), html, now, make(chan struct{}, 1)}
}

// Wake makes Run look at once.
func (d *Dispatcher) Wake() {
	select {
	case d.wake <- struct{}{}:
	default:
	}
}

// Run sends until ctx ends. A call of a provider that is under way then is cut;
// the next run finds out what became of it.
func (d *Dispatcher) Run(ctx context.Context) {
	every(ctx, dispatchEvery, d.wake, func() {
		if err := d.Once(ctx); err != nil && ctx.Err() == nil {
			slog.Error("sending failed; it is tried again", "err", err)
		}
	})
}

// Once sends what is due now.
func (d *Dispatcher) Once(ctx context.Context) error {
	var errs []error
	for range dispatchBatch {
		now := d.now()
		// One at a time, so that no lease runs while another message is sent.
		due, err := d.submissions.ClaimOutbox(ctx, now, now.Add(dispatchLease), 1)
		if err != nil || len(due) == 0 {
			return errors.Join(append(errs, err)...)
		}
		if err := d.one(ctx, due[0]); err != nil {
			errs = append(errs, fmt.Errorf("submission %s: %w", due[0].SubmissionID, err))
		}
	}
	d.Wake()
	return errors.Join(errs...)
}

func backoff(attempts int) time.Duration {
	wait := retryFirst
	for range min(attempts-1, 10) {
		wait *= 2
	}
	return min(wait, retryMax)
}

func (d *Dispatcher) one(ctx context.Context, e domain.OutboxEntry) error {
	now := d.now()
	s, err := d.submissions.Dispatch(ctx, e.SubmissionID, now)
	if err != nil {
		return err
	}
	switch sub := s.Submission; sub.State {
	case domain.SubmissionQueued:
		return d.send(ctx, e, s, now)
	case domain.SubmissionDispatching, domain.SubmissionReconciling:
		switch {
		case !sub.Unanswered(): // the provider surely doesn't have it for those who wait
			return d.send(ctx, e, s, now)
		case sub.Authorization != nil || sub.Begun():
			return d.ask(ctx, e, s, now)
		}
		return d.reconcile(ctx, e, s, now)
	}
	return d.submissions.FinishOutbox(ctx, e.SubmissionID)
}

// revoked says which right to send it is gone, or "". It is ErrUnavailable while
// that can't be known.
func (d *Dispatcher) revoked(ctx context.Context, s domain.DispatchState) (domain.FailureReason, error) {
	may := s.Draft.MaySubmit
	if s.Submission.Authorization != nil {
		may = s.Draft.MaySend
	}
	actors := []domain.Actor{s.Submission.SubmittedBy}
	if s.Submission.ApprovedBy != nil {
		actors = append(actors, *s.Submission.ApprovedBy)
	} else if s.Draft.NeedsApproval() && s.Submission.Authorization == nil {
		return domain.FailureRevoked, nil
	}
	for _, a := range actors {
		by := domain.Caller(a)
		r, stale, err := d.auth.Rights(ctx, by, &s.Mailbox)
		if err != nil {
			return "", err
		}
		if may(by, r) != nil {
			if stale {
				return "", domain.ErrUnavailable
			}
			return domain.FailureRevoked, nil
		}
	}
	if s.Submission.Authorization != nil && !s.Submission.Holds(s.Authorization) {
		return domain.FailureUnauthorized, nil
	}
	return "", nil
}

// fail ends a submission for those of whom the provider has nothing.
func (d *Dispatcher) fail(ctx context.Context, id string, why domain.FailureReason, now time.Time) error {
	_, err := d.submissions.UpdateSubmission(ctx, id, func(s domain.Submission) (domain.Submission, error) {
		s.Fail(why, now)
		return s, nil
	})
	if err != nil {
		return err
	}
	return d.submissions.FinishOutbox(ctx, id)
}

// wait puts a submission back into the queue, for those of whom the provider has
// nothing.
func (d *Dispatcher) wait(ctx context.Context, s domain.Submission, why domain.FailureReason, until, now time.Time) error {
	if now.Sub(s.CreatedAt) > maxWait || until.Sub(s.CreatedAt) > maxWait+retryMax {
		if why == "" {
			why = domain.FailureRejected
		}
		return d.fail(ctx, s.ID, why, now)
	}
	_, err := d.submissions.UpdateSubmission(ctx, s.ID, func(s domain.Submission) (domain.Submission, error) {
		s.State, s.FailureReason, s.RetryAfter, s.FirstAttemptAt = domain.SubmissionQueued, why, until, time.Time{}
		if s.Begun() {
			s.State = domain.SubmissionDispatching
		}
		s.Revision++
		return s, nil
	})
	if err != nil {
		return err
	}
	return d.submissions.RetryOutbox(ctx, s.ID, until)
}

// send checks everything again and calls the provider for those that it surely
// doesn't have.
func (d *Dispatcher) send(ctx context.Context, e domain.OutboxEntry, s domain.DispatchState, now time.Time) error {
	id := s.Submission.ID
	revoked, err := d.revoked(ctx, s)
	if errors.Is(err, domain.ErrUnavailable) {
		// Without an answer from the directory nothing is sent, and nothing changes.
		return d.submissions.RetryOutbox(ctx, id, now.Add(backoff(e.Attempts)))
	} else if err != nil {
		return errors.Join(err, d.wait(ctx, s.Submission, "", now.Add(backoff(e.Attempts)), now))
	}
	if revoked != "" {
		return d.fail(ctx, id, revoked, now)
	}
	if why := s.Failure(); why != "" {
		return d.fail(ctx, id, why, now)
	}
	if until := s.Connection.ThrottledUntil; until.After(now) {
		return d.wait(ctx, s.Submission, domain.FailureThrottled, until, now)
	}
	submitter, account, err := d.account(ctx, s.Connection)
	if errors.Is(err, domain.ErrUnsupported) {
		return d.fail(ctx, id, domain.FailureRejected, now)
	} else if err != nil {
		return errors.Join(err, d.wait(ctx, s.Submission, "", now.Add(backoff(e.Attempts)), now))
	}
	nobody := false
	// From here on a crash leaves DISPATCHING, and the provider may have it.
	sub, err := d.submissions.UpdateSubmission(ctx, id, func(sub domain.Submission) (domain.Submission, error) {
		if nobody = len(sub.Suppress(s.Suppressed, now)) == 0; nobody {
			sub.Fail(domain.FailureSuppressed, now)
			return sub, nil
		}
		sub.Call(now)
		return sub, nil
	})
	if errors.Is(err, domain.ErrAuthorizationRequired) { // it was revoked just now
		return d.fail(ctx, id, domain.FailureUnauthorized, now)
	} else if err != nil {
		return err
	}
	if nobody {
		return d.submissions.FinishOutbox(ctx, id)
	}
	s.Submission = sub
	return d.call(ctx, e, s, submitter, account, false)
}

func ignore(err, known error) error {
	if errors.Is(err, known) {
		return nil
	}
	return err
}

// account returns the submission's own connection. There is no other to fall back to.
func (d *Dispatcher) account(ctx context.Context, c domain.ProviderConnection) (domain.Submitter, domain.Account, error) {
	submitter, ok := d.adapters[c.Adapter].(domain.Submitter)
	if !ok {
		return nil, domain.Account{}, domain.ErrUnsupported
	}
	secret, err := d.secrets.Resolve(ctx, c.CredentialRef)
	return submitter, domain.Account{ConnectionID: c.ID, Credential: secret}, err
}

// reconcile deals with a submission that the provider may have or not. Only a
// repeat that can't send it twice may find out; otherwise it stays unknown.
func (d *Dispatcher) reconcile(ctx context.Context, e domain.OutboxEntry, s domain.DispatchState, now time.Time) error {
	submitter, account, err := d.account(ctx, s.Connection)
	usable := s.Connection.ID == s.Submission.ConnectionID && s.Connection.Enabled && !errors.Is(err, domain.ErrUnsupported)
	if !usable || now.After(s.Submission.FirstAttemptAt.Add(submitter.IdempotencyWindow()-windowMargin)) {
		return d.giveUp(ctx, s.Submission.ID)
	}
	if err != nil {
		return errors.Join(err, d.unknown(ctx, s.Submission.ID, now.Add(backoff(e.Attempts))))
	}
	// A repeat can also be the one that sends it, so it needs what the first did.
	revoked, err := d.revoked(ctx, s)
	if err != nil {
		return errors.Join(ignore(err, domain.ErrUnavailable), d.unknown(ctx, s.Submission.ID, now.Add(backoff(e.Attempts))))
	}
	if revoked != "" || s.Failure() != "" {
		return d.giveUp(ctx, s.Submission.ID)
	}
	return d.call(ctx, e, s, submitter, account, true)
}

// ask finds out what the provider took, and never sends anything. So it needs no
// right, no authorization and no fresh directory. An agent's submission has only
// this way out: a repeat would be one more send. Events can end the wait too.
func (d *Dispatcher) ask(ctx context.Context, e domain.OutboxEntry, s domain.DispatchState, now time.Time) error {
	sub, until := s.Submission, now.Add(backoff(e.Attempts))
	if now.After(sub.FirstAttemptAt.Add(maxWait)) {
		return d.giveUp(ctx, sub.ID)
	}
	if sub.State != domain.SubmissionReconciling { // the answer got lost
		return d.unknown(ctx, sub.ID, until)
	}
	if sub.ProviderMessageID != "" && s.Connection.ID == sub.ConnectionID {
		result, found, err := d.find(ctx, s.Connection, sub.ProviderMessageID, sub.ID)
		if err != nil {
			return errors.Join(err, d.submissions.RetryOutbox(ctx, sub.ID, until))
		}
		if found {
			return d.accept(ctx, s, result, now)
		}
	}
	return d.submissions.RetryOutbox(ctx, sub.ID, until)
}

// find asks the provider for a message of a submission by its ID, if the adapter
// can.
func (d *Dispatcher) find(ctx context.Context, c domain.ProviderConnection, messageID, submissionID string) (r domain.SubmitResult, found bool, err error) {
	finder, ok := d.adapters[c.Adapter].(domain.SubmissionFinder)
	if !ok {
		return r, false, nil
	}
	_, account, err := d.account(ctx, c)
	if err != nil {
		return r, false, err
	}
	limited, cancel := context.WithTimeout(ctx, providerTimeout)
	defer cancel()
	r, key, err := finder.FindSubmission(limited, account, messageID)
	return r, err == nil && key == submissionID, err
}

// unknown marks a submission as one to find out about, and tries again then.
func (d *Dispatcher) unknown(ctx context.Context, id string, until time.Time) error {
	s, err := d.submissions.UpdateSubmission(ctx, id, func(s domain.Submission) (domain.Submission, error) {
		if !s.Unanswered() {
			return s, nil // an event had the answer meanwhile
		}
		s.State, s.RetryAfter = domain.SubmissionReconciling, until
		if s.Authorization != nil || s.Begun() {
			s.RetryAfter = time.Time{} // nothing is sent then
		}
		s.Revision++
		return s, nil
	})
	if err != nil || !s.Unanswered() {
		return err
	}
	return d.submissions.RetryOutbox(ctx, id, until)
}

// giveUp ends the search. Neither sent nor failed is claimed, and it is never
// sent again.
func (d *Dispatcher) giveUp(ctx context.Context, id string) error {
	s, err := d.submissions.UpdateSubmission(ctx, id, func(s domain.Submission) (domain.Submission, error) {
		if !s.Unanswered() || s.FailureReason == domain.FailureTimedOut {
			return s, nil // an event had the answer meanwhile, or none ever comes
		}
		s.State, s.FailureReason, s.RetryAfter = domain.SubmissionReconciling, domain.FailureTimedOut, time.Time{}
		s.Revision++
		return s, nil
	})
	if err != nil || !s.Unanswered() {
		return err
	}
	return d.submissions.FinishOutbox(ctx, id)
}

// call asks the provider to take the message for everyone who is still waiting.
// A refusal of a repeat says nothing about the first try.
func (d *Dispatcher) call(ctx context.Context, e domain.OutboxEntry, s domain.DispatchState, submitter domain.Submitter, account domain.Account, repeat bool) error {
	sub := s.Submission
	message := domain.OutgoingMessage{IdempotencyKey: sub.ID, Content: contentOf(s.Draft), InReplyTo: s.InReplyTo,
		Open: func(ctx context.Context, o domain.StoredObject) (io.ReadCloser, error) {
			return d.objects.Open(ctx, o.ObjectKey, o.ObjectVersion)
		}}
	for _, r := range sub.Recipients {
		if r.State == domain.RecipientQueued {
			message.Recipients = append(message.Recipients, r)
		}
	}
	limited, cancel := context.WithTimeout(ctx, providerTimeout)
	result, err := submitter.Submit(limited, account, message)
	cancel()

	// The answer is kept also when Uplink is told to stop just now.
	ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	now := d.now()
	var throttled *domain.ThrottledError
	switch {
	case err == nil:
		return d.accept(ctx, s, result, now)
	case errors.Is(err, domain.ErrRejected) && repeat:
		return d.giveUp(ctx, sub.ID)
	case errors.Is(err, domain.ErrRejected):
		return d.fail(ctx, sub.ID, domain.FailureRejected, now)
	case errors.As(err, &throttled):
		until := throttled.Until
		if soonest := now.Add(retryFirst); until.Before(soonest) {
			until = soonest
		}
		if err := d.submissions.ThrottleConnection(ctx, account.ConnectionID, until); err != nil || repeat {
			return errors.Join(err, d.unknown(ctx, sub.ID, until))
		}
		why := domain.FailureThrottled
		if throttled.Quota {
			why = domain.FailureQuota
		}
		return d.wait(ctx, sub, why, until, now)
	}
	// The cause can quote the provider's answer, so it isn't logged.
	slog.Warn("a provider did not say whether it took a message", "submission_id", sub.ID, "connection_id", account.ConnectionID)
	return d.unknown(ctx, sub.ID, now.Add(backoff(e.Attempts)))
}

func contentOf(d domain.Draft) domain.MessageContent {
	c := domain.MessageContent{From: d.From, ReplyTo: d.ResolvedReplyTo(), To: d.To, Cc: d.Cc, Subject: d.Subject, BodyText: d.BodyText, BodyHTML: d.BodyHTML}
	for _, a := range d.Attachments {
		c.Attachments = append(c.Attachments, a.StoredObject)
	}
	return c
}

// accept records that the provider has the message. Whoever learns it first does
// so: the answer to a call, or an event.
func (d *Dispatcher) accept(ctx context.Context, s domain.DispatchState, result domain.SubmitResult, now time.Time) error {
	if result.AcceptedAt.IsZero() {
		result.AcceptedAt = now
	}
	content, sub := contentOf(s.Draft), s.Submission
	content.SentAt = result.AcceptedAt
	if content.HasHTML = content.BodyHTML != ""; content.HasHTML { // the copy is shown as other mail is
		_, blocks := d.html.ReadHTML(content.BodyHTML)
		encoded, err := domain.EncodeBlocks(blocks)
		if err != nil {
			return err
		}
		content.Blocks = encoded
	}
	_, err := d.submissions.AcceptSubmission(ctx, sub.ID, content, domain.Delivery{MailboxID: sub.MailboxID, ThreadKey: s.ThreadKey, Direction: domain.Outbound,
		Folder: domain.FolderSent, Read: true, Bcc: s.Draft.Bcc, SubmissionID: sub.ID}, now.Add(retryFirst), func(s domain.Submission) (domain.Submission, error) {
		s.Accept(result, now)
		return s, nil
	})
	return ignore(err, domain.ErrStateConflict)
}

// Observe records what a provider says about a message of its connection. It
// reports whether that is a message that Uplink knows; news about any other
// changes nothing.
func (d *Dispatcher) Observe(ctx context.Context, c domain.ProviderConnection, e domain.DeliveryEvent) (known bool, err error) {
	s, err := d.submissions.SubmissionOf(ctx, c.ID, e.ProviderMessageID)
	if errors.Is(err, domain.ErrNotFound) {
		if known, err := d.recover(ctx, c, e); err != nil || !known {
			return false, err
		}
		s, err = d.submissions.SubmissionOf(ctx, c.ID, e.ProviderMessageID)
	}
	if err != nil {
		return false, err
	}
	if s.Unanswered() {
		if err := d.settle(ctx, c, s, e); err != nil {
			return true, err
		}
	}
	var named []string
	if _, err := d.submissions.UpdateSubmission(ctx, s.ID, func(s domain.Submission) (domain.Submission, error) {
		named = s.Observe(e, d.now())
		return s, nil
	}); err != nil {
		return true, err
	}
	if e.Suppress == "" {
		return true, nil
	}
	for _, address := range named {
		if err := d.submissions.Suppress(ctx, address, e.Suppress); err != nil {
			return true, err
		}
	}
	return true, nil
}

// settle learns from an event, and then from the provider, who of a submission got
// the message. Neither sends anything.
func (d *Dispatcher) settle(ctx context.Context, c domain.ProviderConnection, sub domain.Submission, e domain.DeliveryEvent) error {
	s, err := d.submissions.Dispatch(ctx, sub.ID, d.now())
	if err != nil {
		return err
	}
	told := domain.SubmitResult{ProviderMessageID: e.ProviderMessageID, AcceptedAt: e.AcceptedAt, Recipients: map[string]domain.RecipientState{}}
	for _, r := range sub.Recipients {
		told.Recipients[r.Address] = domain.RecipientQueued
		if e.Names(r.Address) {
			told.Recipients[r.Address] = r.State.After(e.State)
		}
	}
	if err := d.accept(ctx, s, told, d.now()); err != nil {
		return err
	}
	result, found, err := d.find(ctx, c, e.ProviderMessageID, sub.ID)
	if err != nil || !found {
		return err
	}
	return d.accept(ctx, s, result, d.now())
}

// recover finds the submission that nobody knew the outcome of, when an event
// claims to be about it. Unless the event itself proves that, the provider is asked
// for the message by its ID. This also works after the time for repeats is over.
func (d *Dispatcher) recover(ctx context.Context, c domain.ProviderConnection, e domain.DeliveryEvent) (bool, error) {
	if e.IdempotencyKey == "" {
		return false, nil
	}
	s, err := d.submissions.Dispatch(ctx, e.IdempotencyKey, d.now())
	if err != nil {
		return false, ignore(err, domain.ErrNotFound)
	}
	// While it is DISPATCHING the answer to the call may still come.
	if s.Submission.ConnectionID != c.ID || s.Submission.State != domain.SubmissionReconciling {
		return false, nil
	}
	if !e.AcceptedAt.IsZero() {
		return true, d.accept(ctx, s, domain.SubmitResult{ProviderMessageID: e.ProviderMessageID, AcceptedAt: e.AcceptedAt}, d.now())
	}
	result, found, err := d.find(ctx, c, e.ProviderMessageID, s.Submission.ID)
	if err != nil || !found {
		return false, err
	}
	return true, d.accept(ctx, s, result, d.now())
}
