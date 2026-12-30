// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/Work-Fort/Uplink/internal/domain"
)

const (
	// lookBack is how long before its webhook an event is looked for.
	lookBack = 48 * time.Hour
	// clockSkew is how far the provider's clock may be off.
	clockSkew = 10 * time.Minute
)

// errEvidence stands for a cause that can quote the provider's answer.
var errEvidence = errors.New("the provider did not say what became of a message")

// bound says whether a direction of a domain uses the connection now.
func (h *Webhooks) bound(ctx context.Context, connectionID, name string, dir domain.Direction) (bool, error) {
	d, err := h.domains.DomainNamed(ctx, name)
	if errors.Is(err, domain.ErrNotFound) {
		return false, nil
	}
	return err == nil && d.Binding(dir).ConnectionID == connectionID, err
}

// prove processes a webhook that proves nothing. Without evidence nothing changes,
// and it is looked for again until the time for that is over.
func (h *Webhooks) prove(ctx context.Context, c domain.ProviderConnection, prover domain.DeliveryProver, e domain.StoredWebhook) (done bool, err error) {
	done, err = h.evidence(ctx, c, prover, e)
	if !done && ctx.Err() == nil && h.now().Sub(e.ReceivedAt) > unknownFor {
		slog.Warn("a webhook about sent mail was never confirmed, so it changed nothing more", "connection_id", c.ID)
		return true, nil
	}
	return done, err
}

// evidence asks the provider's API about the submission that a webhook hints at, and
// applies what it says. It is done once that has the event of the webhook.
func (h *Webhooks) evidence(ctx context.Context, c domain.ProviderConnection, prover domain.DeliveryProver, e domain.StoredWebhook) (done bool, err error) {
	hint, err := prover.DeliveryHint(e.Payload)
	if err != nil {
		return false, err
	}
	s, err := h.out.hinted(ctx, c, hint)
	if err != nil {
		return false, ignore(err, domain.ErrNotFound)
	}
	_, name, err := domain.NormalizeAddress("from", s.Draft.From.Address)
	if err != nil {
		return false, err
	}
	if bound, err := h.bound(ctx, c.ID, name, domain.Outbound); err != nil || !bound {
		return false, err
	}
	secret, err := h.secrets.Resolve(ctx, c.CredentialRef)
	if err != nil {
		return false, err
	}
	since := s.Submission.CreatedAt.Add(-clockSkew)
	if earliest := e.ReceivedAt.Add(-lookBack); since.Before(earliest) {
		since = earliest
	}
	limited, cancel := context.WithTimeout(ctx, providerTimeout)
	defer cancel()
	found, err := prover.ProveDeliveries(limited, domain.Account{ConnectionID: c.ID, Credential: secret}, domain.DeliveryQuery{Domain: name,
		ProviderMessageID: s.Submission.ProviderMessageID, IdempotencyKey: s.Submission.ID, Since: since, Until: h.now().Add(clockSkew)})
	if err != nil {
		var throttled *domain.ThrottledError
		if errors.As(err, &throttled) {
			return false, throttled
		}
		return false, errEvidence
	}
	for _, p := range found {
		if !slices.ContainsFunc(s.Submission.Recipients, func(r domain.Recipient) bool { return p.Names(r.Address) }) {
			continue // it isn't about anyone that this was sent to
		}
		known, err := h.store.EventConfirmed(ctx, c.ID, p.ID)
		if err != nil {
			return false, err
		}
		if !known {
			// Applying it twice changes nothing, so it is remembered afterwards.
			p.IdempotencyKey, p.AcceptedAt = s.Submission.ID, p.OccurredAt
			if known, err = h.out.Observe(ctx, c, p.DeliveryEvent); err != nil || !known {
				return false, err
			}
			if err := h.store.ConfirmEvent(ctx, c.ID, p.ID, h.now()); err != nil {
				return false, err
			}
		}
		done = done || p.ID == hint.EventID
	}
	return done, nil
}

// hinted finds the submission of this connection that a hint is about. While the
// answer to its call can still come there is none.
func (d *Dispatcher) hinted(ctx context.Context, c domain.ProviderConnection, hint domain.DeliveryHint) (domain.DispatchState, error) {
	known, err := d.submissions.SubmissionOf(ctx, c.ID, hint.ProviderMessageID)
	if err == nil {
		return d.submissions.Dispatch(ctx, known.ID, d.now())
	}
	if !errors.Is(err, domain.ErrNotFound) || hint.IdempotencyKey == "" {
		return domain.DispatchState{}, err
	}
	s, err := d.submissions.Dispatch(ctx, hint.IdempotencyKey, d.now())
	if err == nil && (s.Submission.ConnectionID != c.ID || s.Submission.State != domain.SubmissionReconciling || s.Submission.ProviderMessageID != "") {
		return domain.DispatchState{}, domain.ErrNotFound
	}
	return s, err
}
