// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"time"

	"github.com/Work-Fort/Uplink/internal/domain"
)

const (
	streamEvery = time.Second
	streamBatch = 100
)

// Events tells callers what changed in a mailbox.
type Events struct {
	mailboxes domain.MailboxStore
	store     domain.EventStore
	auth      Authority
	pages     *Pager
}

// NewEvents returns an Events.
func NewEvents(mailboxes domain.MailboxStore, store domain.EventStore, auth Authority, pages *Pager) *Events {
	return &Events{mailboxes, store, auth, pages}
}

// EventView is an event with its cursor.
type EventView struct {
	domain.Event
	Cursor string
}

func (e *Events) mayRead(ctx context.Context, by domain.Caller, mailboxID string) (domain.Rights, error) {
	if mailboxID == "" {
		return domain.Rights{}, domain.Invalid("mailbox_id", "it is required")
	}
	r, err := rights(ctx, e.mailboxes, e.auth, by, mailboxID)
	if err == nil && !r.Read {
		err = domain.ErrPermissionDenied
	}
	return r, err
}

// maySee says whether someone with these rights gets an event of that kind. One of
// a kind without a rule goes to nobody.
func maySee(r domain.Rights, k domain.EventKind) bool {
	switch k {
	case domain.EventDraftCreated, domain.EventDraftUpdated, domain.EventDraftDeleted:
		return r.Read && r.SeeDraft
	case domain.EventDeliveryCreated, domain.EventDeliveryUpdated, domain.EventSubmissionCreated, domain.EventSubmissionUpdated, domain.EventMailboxUpdated:
		return r.Read
	}
	return false
}

func (e *Events) position(mailboxID, cursor string) (int64, error) {
	if cursor == "" {
		return 0, nil
	}
	return e.pages.openCursor(mailboxID, cursor)
}

// List returns the events after a cursor, and the cursor to go on from.
func (e *Events) List(ctx context.Context, by domain.Caller, mailboxID, cursor string, limit int32) ([]EventView, string, error) {
	if _, err := e.mayRead(ctx, by, mailboxID); err != nil {
		return nil, "", err
	}
	if limit < 0 {
		return nil, "", domain.Invalid("limit", "it can't be negative")
	}
	n, err := PageRequest{Size: limit}.size()
	if err != nil {
		return nil, "", err
	}
	after, err := e.position(mailboxID, cursor)
	if err != nil {
		return nil, "", err
	}
	if cursor != "" && after == 0 {
		after = -1 // from before the first event, which can be gone by now
	}
	found, err := e.store.Events(ctx, mailboxID, after, n)
	if err != nil {
		return nil, "", err
	}
	next := max(after, 0)
	if len(found) > 0 {
		next = found[len(found)-1].Sequence
	} else if cursor == "" {
		// Nothing is left of what was before, so there is nothing to miss.
		if next, err = e.store.LastEvent(ctx, mailboxID); err != nil {
			return nil, "", err
		}
	}
	// The rights that count are those after the events were read.
	var out []EventView
	for _, one := range found {
		r, err := e.mayRead(ctx, by, mailboxID)
		if err != nil {
			return nil, "", err
		}
		if maySee(r, one.Kind) {
			out = append(out, EventView{one, e.pages.cursor(mailboxID, one.Sequence)})
		}
	}
	return out, e.pages.cursor(mailboxID, next), nil
}

// Stream is an open stream of one caller.
type Stream struct {
	events    *Events
	mailboxID string
	after     int64
}

// Open checks a stream before it starts. Without a cursor it has only new events.
func (e *Events) Open(ctx context.Context, by domain.Caller, mailboxID, cursor string) (*Stream, error) {
	if _, err := e.mayRead(ctx, by, mailboxID); err != nil {
		return nil, err
	}
	after, err := e.position(mailboxID, cursor)
	if err != nil {
		return nil, err
	}
	if cursor == "" {
		after, err = e.store.LastEvent(ctx, mailboxID)
	} else {
		if after == 0 {
			after = -1
		}
		_, err = e.store.Events(ctx, mailboxID, after, 1) // is the cursor too old?
	}
	return &Stream{e, mailboxID, after}, err
}

// Run sends events until ctx ends, send fails or the caller loses the right to
// read. who signs the caller in again; it and the rights are asked before every
// event, and regularly without one.
func (s *Stream) Run(ctx context.Context, who func() (domain.Caller, error), send func(EventView) error) error {
	t := time.NewTicker(streamEvery)
	defer t.Stop()
	check := func() (domain.Rights, error) {
		by, err := who()
		if err != nil {
			return domain.Rights{}, err
		}
		return s.events.mayRead(ctx, by, s.mailboxID)
	}
	for {
		if _, err := check(); err != nil {
			return err
		}
		found, err := s.events.store.Events(ctx, s.mailboxID, s.after, streamBatch)
		if err != nil {
			return err
		}
		for _, one := range found {
			r, err := check()
			if err != nil {
				return err
			}
			if maySee(r, one.Kind) {
				if err := send(EventView{one, s.events.pages.cursor(s.mailboxID, one.Sequence)}); err != nil {
					return err
				}
			}
			s.after = one.Sequence
		}
		if len(found) == streamBatch {
			continue
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
}
