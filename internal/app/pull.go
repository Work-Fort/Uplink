// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/Work-Fort/Uplink/internal/domain"
)

const (
	// pullEvery is how often each account is looked at; pullTick how often Uplink
	// looks for accounts that are due.
	pullEvery = time.Minute
	pullTick  = 5 * time.Second
	// pullTimeout is for reading an account, and pullWork for storing the mail too.
	// Both end well before the lease does.
	pullTimeout = 4 * time.Minute
	pullWork    = 8 * time.Minute
	pullLease   = 10 * time.Minute
	// maxPulls bounds the accounts that are read at the same time, and so the memory.
	maxPulls = 4
	// maxBatches bounds Once.
	maxBatches = 100
)

// Puller fetches mail from accounts that don't announce it.
type Puller struct {
	store    domain.PullStore
	adapters domain.ProviderRegistry
	secrets  domain.SecretResolver
	in       *Inbound
	now      func() time.Time
	wake     chan struct{}
}

// NewPuller returns a Puller.
func NewPuller(store domain.PullStore, adapters domain.ProviderRegistry, secrets domain.SecretResolver, in *Inbound, now func() time.Time) *Puller {
	return &Puller{store, adapters, secrets, in, now, make(chan struct{}, 1)}
}

// claim leases an account that is due. It fails with ErrNotFound without one.
func (p *Puller) claim(ctx context.Context) (domain.PullLease, error) {
	var kinds []domain.AdapterKind
	for kind, a := range p.adapters {
		if _, ok := a.(domain.CheckpointPuller); ok {
			kinds = append(kinds, kind)
		}
	}
	now := p.now()
	return p.store.ClaimPull(ctx, kinds, now, now.Add(pullLease))
}

// Run pulls until ctx ends, and waits for what is under way. A slow server holds up
// only its own connection.
func (p *Puller) Run(ctx context.Context) {
	var running sync.WaitGroup
	defer running.Wait()
	slots := make(chan struct{}, maxPulls)
	every(ctx, pullTick, p.wake, func() {
		for ctx.Err() == nil {
			select {
			case slots <- struct{}{}:
			default:
				return // the next one that ends looks again
			}
			l, err := p.claim(ctx)
			if err != nil {
				<-slots
				if !errors.Is(err, domain.ErrNotFound) && ctx.Err() == nil {
					slog.Error("looking for mail accounts to read failed; it is tried again", "err", err)
				}
				return
			}
			running.Go(func() {
				p.report(ctx, l, p.one(ctx, l))
				<-slots
				select {
				case p.wake <- struct{}{}:
				default:
				}
			})
		}
	})
}

// report logs why an account wasn't read. The adapter's errors are safe to log.
func (*Puller) report(ctx context.Context, l domain.PullLease, err error) {
	if err != nil && ctx.Err() == nil {
		slog.Error("a mail account could not be read; it is tried again", "connection_id", l.Connection.ID, "err", err)
	}
}

// Once pulls what is due now, one account after the other.
func (p *Puller) Once(ctx context.Context) error {
	var errs []error
	for range maxBatches {
		l, err := p.claim(ctx)
		if errors.Is(err, domain.ErrNotFound) {
			break
		} else if err != nil {
			return errors.Join(append(errs, err)...)
		}
		errs = append(errs, p.one(ctx, l))
	}
	return errors.Join(errs...)
}

// one reads a batch of an account, and says when it is due again.
func (p *Puller) one(ctx context.Context, l domain.PullLease) error {
	limited, cancel := context.WithTimeout(ctx, pullWork)
	more, err := p.pull(limited, l)
	cancel()
	next := p.now()
	if err != nil {
		next = next.Add(backoff(l.Attempts))
	} else if !more {
		next = next.Add(pullEvery)
	}
	// Also when Uplink is told to stop, so that the next run needn't wait for the lease.
	last, done := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer done()
	return errors.Join(err, p.store.ReleasePull(last, l, err == nil, next))
}

// pull stores the new mail, and only then how far it got. After a failure the same
// mail comes again, and Receive knows what it already has.
func (p *Puller) pull(ctx context.Context, l domain.PullLease) (more bool, err error) {
	c := l.Connection
	puller, ok := p.adapters[c.Adapter].(domain.CheckpointPuller)
	if !ok {
		return false, domain.ErrUnsupported
	}
	secret, err := p.secrets.Resolve(ctx, c.CredentialRef)
	if err != nil {
		return false, err
	}
	var before string
	var known bool
	limited, cancel := context.WithTimeout(ctx, pullTimeout)
	defer cancel()
	r, err := puller.Pull(limited, domain.Account{ConnectionID: c.ID, Credential: secret}, func(s domain.PullScope) (string, bool, error) {
		var err error
		before, known, err = p.store.Checkpoint(limited, l, s)
		return before, known, err
	})
	if err != nil {
		return false, err
	}
	if !known {
		slog.Info("a mail account is read from now on; mail that was there before stays there", "connection_id", c.ID)
	}
	for _, m := range r.Mail {
		// No protocol for reading mail shows the envelope, whatever the adapter says.
		m.Provenance, m.EnvelopeRecipients = domain.AmbiguousUnproven, nil
		if err := p.in.Receive(ctx, c.ID, m); err != nil {
			return false, err
		}
	}
	if known && r.Checkpoint == before {
		return r.More, nil
	}
	err = p.store.SaveCheckpoint(ctx, l, r.Scope, r.Checkpoint)
	if errors.Is(err, domain.ErrStateConflict) { // the domains changed: start over for the new ones
		return true, nil
	}
	return r.More, err
}
