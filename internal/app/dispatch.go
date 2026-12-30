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
	now         func() time.Time
	wake        chan struct{}
}

// NewDispatcher returns a Dispatcher.
func NewDispatcher(submissions domain.SubmissionStore, auth Authority, adapters domain.ProviderRegistry, secrets domain.SecretResolver, objects domain.ObjectStore, now func() time.Time) *Dispatcher {
	return &Dispatcher{submissions, auth, adapters, secrets, orMissing(objects), now, make(chan struct{}, 1)}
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
	switch s.Submission.State {
	case domain.SubmissionQueued:
		return d.send(ctx, e, s, now)
	case domain.SubmissionDispatching, domain.SubmissionReconciling:
		return d.reconcile(ctx, e, s, now)
	}
	return d.submissions.FinishOutbox(ctx, e.SubmissionID)
}

// revoked says whether a right of those who sent it is gone. It is ErrUnavailable
// while that can't be known.
func (d *Dispatcher) revoked(ctx context.Context, s domain.DispatchState) (bool, error) {
	actors := []domain.Actor{s.Submission.SubmittedBy}
	if s.Submission.ApprovedBy != nil {
		actors = append(actors, *s.Submission.ApprovedBy)
	} else if s.Draft.NeedsApproval() {
		return true, nil
	}
	for _, a := range actors {
		by := domain.Caller(a)
		r, stale, err := d.auth.Rights(ctx, by, &s.Mailbox)
		if err != nil {
			return false, err
		}
		if s.Draft.MaySubmit(by, r) != nil {
			if stale {
				return false, domain.ErrUnavailable
			}
			return true, nil
		}
	}
	return false, nil
}

// fail ends a submission of which the provider has nothing.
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

// wait puts a submission of which the provider has nothing back into the queue.
func (d *Dispatcher) wait(ctx context.Context, s domain.Submission, why domain.FailureReason, until, now time.Time) error {
	if now.Sub(s.CreatedAt) > maxWait || until.Sub(s.CreatedAt) > maxWait+retryMax {
		if why == "" {
			why = domain.FailureRejected
		}
		return d.fail(ctx, s.ID, why, now)
	}
	_, err := d.submissions.UpdateSubmission(ctx, s.ID, func(s domain.Submission) (domain.Submission, error) {
		s.State, s.FailureReason, s.RetryAfter, s.FirstAttemptAt = domain.SubmissionQueued, why, until, time.Time{}
		s.Revision++
		return s, nil
	})
	if err != nil {
		return err
	}
	return d.submissions.RetryOutbox(ctx, s.ID, until)
}

// send checks everything again and calls the provider for the first time.
func (d *Dispatcher) send(ctx context.Context, e domain.OutboxEntry, s domain.DispatchState, now time.Time) error {
	id := s.Submission.ID
	revoked, err := d.revoked(ctx, s)
	if err != nil {
		// Without an answer from the directory nothing is sent, and nothing is lost.
		return errors.Join(ignore(err, domain.ErrUnavailable), d.wait(ctx, s.Submission, "", now.Add(backoff(e.Attempts)), now))
	}
	if revoked {
		return d.fail(ctx, id, domain.FailureRevoked, now)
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
		sub.State, sub.FirstAttemptAt, sub.FailureReason, sub.RetryAfter = domain.SubmissionDispatching, now, "", time.Time{}
		sub.Revision++
		return sub, nil
	})
	if err != nil {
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
	if revoked || s.Failure() != "" {
		return d.giveUp(ctx, s.Submission.ID)
	}
	return d.call(ctx, e, s, submitter, account, true)
}

// unknown marks a submission as one to find out about, and tries again then.
func (d *Dispatcher) unknown(ctx context.Context, id string, until time.Time) error {
	s, err := d.submissions.UpdateSubmission(ctx, id, func(s domain.Submission) (domain.Submission, error) {
		if s.DeliveryID != "" {
			return s, nil // an event had the answer meanwhile
		}
		s.State, s.RetryAfter = domain.SubmissionReconciling, until
		s.Revision++
		return s, nil
	})
	if err != nil || s.DeliveryID != "" {
		return err
	}
	return d.submissions.RetryOutbox(ctx, id, until)
}

// giveUp ends the search. Neither sent nor failed is claimed, and it is never
// sent again.
func (d *Dispatcher) giveUp(ctx context.Context, id string) error {
	s, err := d.submissions.UpdateSubmission(ctx, id, func(s domain.Submission) (domain.Submission, error) {
		if s.DeliveryID != "" {
			return s, nil // an event had the answer meanwhile
		}
		s.State, s.FailureReason, s.RetryAfter = domain.SubmissionReconciling, domain.FailureTimedOut, time.Time{}
		s.Revision++
		return s, nil
	})
	if err != nil || s.DeliveryID != "" {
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
	c := domain.MessageContent{From: d.From, ReplyTo: d.ResolvedReplyTo(), To: d.To, Cc: d.Cc, Subject: d.Subject, BodyText: d.BodyText}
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
	_, err := d.submissions.AcceptSubmission(ctx, sub.ID, content, domain.Delivery{MailboxID: sub.MailboxID, ThreadKey: s.ThreadKey, Direction: domain.Outbound,
		Folder: domain.FolderSent, Read: true, Bcc: s.Draft.Bcc, SubmissionID: sub.ID}, func(s domain.Submission) (domain.Submission, error) {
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
	finder, ok := d.adapters[c.Adapter].(domain.SubmissionFinder)
	if !ok {
		return false, nil
	}
	_, account, err := d.account(ctx, c)
	if err != nil {
		return false, err
	}
	limited, cancel := context.WithTimeout(ctx, providerTimeout)
	defer cancel()
	result, key, err := finder.FindSubmission(limited, account, e.ProviderMessageID)
	if err != nil || key != s.Submission.ID {
		return false, err
	}
	return true, d.accept(ctx, s, result, d.now())
}
