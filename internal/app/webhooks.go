// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/Work-Fort/Uplink/internal/domain"
)

const (
	// webhookSecret after a credential_ref names the signing secrets of the
	// connection's webhook endpoints.
	webhookSecret = ".webhook"
	webhookBatch  = 20
	webhookLease  = 5 * time.Minute
	// fetchTimeout is well below the lease, and enough for a large message.
	fetchTimeout = 2 * time.Minute
	// fetchFor is how long Uplink goes on asking for a message that it was told of.
	fetchFor = 72 * time.Hour
	// unknownFor is how long an event may be about a message that Uplink doesn't
	// know yet: until every repeat of a call without an answer is over.
	unknownFor = 26 * time.Hour
)

// ConnectionReader finds connections.
type ConnectionReader interface {
	Connection(ctx context.Context, id string) (domain.ProviderConnection, error)
}

// Webhooks takes the events of providers, and processes them later.
type Webhooks struct {
	connections ConnectionReader
	store       domain.WebhookStore
	adapters    domain.ProviderRegistry
	secrets     domain.SecretResolver
	in          *Inbound
	out         *Dispatcher
	now         func() time.Time
	wake        chan struct{}
}

// NewWebhooks returns a Webhooks.
func NewWebhooks(connections ConnectionReader, store domain.WebhookStore, adapters domain.ProviderRegistry, secrets domain.SecretResolver, in *Inbound, out *Dispatcher, now func() time.Time) *Webhooks {
	return &Webhooks{connections, store, adapters, secrets, in, out, now, make(chan struct{}, 1)}
}

// Accept verifies a call and stores its event. When it returns nil the event is
// safe. Which connection it is for follows from the route alone. An unknown
// connection is refused as a wrong signature is.
func (h *Webhooks) Accept(ctx context.Context, connectionID string, headers map[string][]string, body []byte) error {
	c, err := h.connections.Connection(ctx, connectionID)
	if errors.Is(err, domain.ErrNotFound) {
		return domain.ErrUnauthenticated
	} else if err != nil {
		return h.unavailable(connectionID, "the database did not answer")
	}
	reader, ok := h.adapters[c.Adapter].(domain.WebhookReader)
	if !ok {
		return domain.ErrUnauthenticated
	}
	secret, err := h.secrets.Resolve(ctx, c.CredentialRef+webhookSecret)
	if err != nil {
		return h.unavailable(connectionID, "the signing secret can't be read")
	}
	now := h.now()
	event, err := reader.ReadWebhook(secret, domain.Webhook{Headers: headers, Body: body, Now: now})
	if err != nil {
		return err
	}
	if !c.Enabled {
		return h.unavailable(connectionID, "the connection is off")
	}
	if _, err := h.store.SaveWebhook(ctx, domain.StoredWebhook{ConnectionID: c.ID, WebhookEvent: event, ReceivedAt: now}); err != nil {
		return h.unavailable(connectionID, "the event can't be stored")
	}
	select {
	case h.wake <- struct{}{}:
	default:
	}
	return nil
}

// unavailable makes the provider try again later.
func (h *Webhooks) unavailable(connectionID, why string) error {
	slog.Error("a webhook could not be taken", "connection_id", connectionID, "why", why)
	return domain.ErrUnavailable
}

// Run processes events until ctx ends.
func (h *Webhooks) Run(ctx context.Context) {
	every(ctx, dispatchEvery, h.wake, func() {
		if err := h.Once(ctx); err != nil && ctx.Err() == nil {
			slog.Error("processing webhooks failed; it is tried again", "err", err)
		}
	})
}

// Once processes what is due now.
func (h *Webhooks) Once(ctx context.Context) error {
	var errs []error
	for range webhookBatch {
		now := h.now()
		due, err := h.store.ClaimWebhooks(ctx, now, now.Add(webhookLease), 1)
		if err != nil || len(due) == 0 {
			return errors.Join(append(errs, err)...)
		}
		if err := h.one(ctx, due[0]); err != nil {
			errs = append(errs, fmt.Errorf("an event of connection %s: %w", due[0].ConnectionID, err))
		}
	}
	return errors.Join(errs...)
}

func (h *Webhooks) one(ctx context.Context, e domain.StoredWebhook) error {
	c, err := h.connections.Connection(ctx, e.ConnectionID)
	if errors.Is(err, domain.ErrNotFound) {
		return h.store.FinishWebhook(ctx, e.ConnectionID, e.ID)
	} else if err != nil {
		return err // the lease ends by itself
	}
	retry := func(at time.Time) error { return h.store.RetryWebhook(ctx, e.ConnectionID, e.ID, at) }
	now := h.now()
	if !c.Enabled {
		return retry(now.Add(retryMax))
	}
	done := true
	switch adapter := h.adapters[c.Adapter]; e.Kind {
	case domain.WebhookInbound:
		if handler, ok := adapter.(domain.InboundWebhookHandler); ok {
			err = h.inbound(ctx, c, handler, e)
		}
	case domain.WebhookDelivery:
		if handler, ok := adapter.(domain.DeliveryEventHandler); ok {
			done, err = h.delivery(ctx, c, handler, e)
		}
	}
	var throttled *domain.ThrottledError
	switch {
	case errors.As(err, &throttled):
		until := throttled.Until
		if soonest := now.Add(time.Second); until.Before(soonest) {
			until = soonest
		}
		return retry(until)
	case err != nil:
		return errors.Join(err, retry(now.Add(backoff(e.Attempts))))
	case !done:
		return retry(now.Add(backoff(e.Attempts)))
	}
	return h.store.FinishWebhook(ctx, e.ConnectionID, e.ID)
}

// errFetch stands for a cause that can quote the provider's answer, so that it
// isn't logged.
var errFetch = errors.New("the provider did not hand out a message")

func (h *Webhooks) inbound(ctx context.Context, c domain.ProviderConnection, handler domain.InboundWebhookHandler, e domain.StoredWebhook) error {
	secret, err := h.secrets.Resolve(ctx, c.CredentialRef)
	if err != nil {
		return err
	}
	limited, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	m, err := handler.FetchInbound(limited, domain.Account{ConnectionID: c.ID, Credential: secret}, e.Payload)
	if err != nil {
		if h.now().Sub(e.ReceivedAt) < fetchFor {
			var throttled *domain.ThrottledError
			if errors.As(err, &throttled) {
				return throttled
			}
			return errFetch
		}
		// What there is of it still says who it may be for.
		m.Unreadable = true
	}
	return h.in.Receive(ctx, c.ID, m)
}

func (h *Webhooks) delivery(ctx context.Context, c domain.ProviderConnection, handler domain.DeliveryEventHandler, e domain.StoredWebhook) (done bool, err error) {
	news, err := handler.DeliveryEvents(e.Payload)
	if err != nil {
		return false, err
	}
	done = true
	for _, n := range news {
		known, err := h.out.Observe(ctx, c, n)
		if err != nil {
			return false, err
		}
		done = done && known
	}
	// An event can be faster than the answer to the call that sent the message.
	return done || h.now().Sub(e.ReceivedAt) > unknownFor, nil
}
