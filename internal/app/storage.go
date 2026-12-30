// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/Work-Fort/Uplink/internal/domain"
)

// Storage says what Uplink stores.
type Storage struct {
	mailboxes domain.MailboxStore
	store     domain.StorageStore
	auth      *Authorizer
	pages     *Pager
	now       func() time.Time
}

// NewStorage returns a Storage.
func NewStorage(mailboxes domain.MailboxStore, store domain.StorageStore, auth *Authorizer, pages *Pager, now func() time.Time) *Storage {
	return &Storage{mailboxes, store, auth, pages, now}
}

// StorageReport is one page of what a caller may know. Totals says whether that
// includes the figures of the Fort.
type StorageReport struct {
	domain.StorageUsage
	Totals    bool
	PendingGC *int64
	Next      string
}

// views are the buckets that the caller may see.
func (s *Storage) views(ctx context.Context, by domain.Caller, access domain.Access) (out []domain.BucketView, _ error) {
	effects := access.Granted(by, domain.PermStorageReadReclaim, nil)
	for after := ""; ; {
		batch, err := s.mailboxes.Mailboxes(ctx, domain.Page{After: after, Limit: maxPage})
		if err != nil {
			return nil, err
		}
		for _, m := range batch {
			if access.Rights(by, &m).Read {
				out = append(out, domain.BucketView{BucketRef: domain.BucketRef{Kind: domain.BucketMailbox, ID: m.ID}, Name: m.Name,
					Reclaim: effects && access.Granted(by, domain.PermStoragePrune, &m)})
			}
		}
		if len(batch) < maxPage {
			break
		}
		after = batch[len(batch)-1].ID
	}
	if access.Granted(by, domain.PermQuarantineManage, nil) {
		out = append(out, domain.BucketView{BucketRef: domain.BucketRef{Kind: domain.BucketQuarantine, ID: domain.BucketQuarantine},
			Reclaim: effects && access.Granted(by, domain.PermStoragePrune, nil)})
	}
	return out, nil
}

// Usage counts what is stored now, for one caller.
func (s *Storage) Usage(ctx context.Context, by domain.Caller, kind string, r PageRequest) (out StorageReport, err error) {
	access, _, err := s.auth.Access(ctx)
	if err != nil {
		return out, err
	}
	size, err := r.size()
	if err != nil {
		return out, err
	}
	b := s.pages.bind(by, "storage", r.Size, kind)
	token, err := s.pages.open(b, r.Token)
	if err != nil {
		return out, err
	}
	views, err := s.views(ctx, by, access)
	if err != nil {
		return out, err
	}
	asOf, count := s.now(), domain.NewStorageCount(views)
	if err := s.store.StoredObjects(ctx, count.Add); err != nil {
		return out, err
	}
	out.StorageUsage, out.AsOf = count.Usage(), asOf
	if out.Totals = access.Granted(by, domain.PermStorageReadTotals, nil); out.Totals {
		if out.PendingGC, err = s.store.PendingGarbage(ctx, asOf); err != nil {
			return out, err
		}
	} else {
		out.Total = nil
	}
	out.Buckets, out.Next, err = s.page(b, out.Buckets, kind, token, size)
	return out, err
}

// position is the place of a bucket in the list, which goes by size.
type position struct {
	Live     *int64
	Kind, ID string
}

func (s *Storage) page(b binding, all []domain.BucketUsage, kind, token string, size int) ([]domain.BucketUsage, string, error) {
	if kind != "" {
		all = slices.DeleteFunc(all, func(u domain.BucketUsage) bool { return u.Kind != kind })
	}
	if token != "" {
		var p position
		if err := json.Unmarshal([]byte(token), &p); err != nil {
			return nil, "", err
		}
		last := domain.BucketUsage{BucketView: domain.BucketView{BucketRef: domain.BucketRef{Kind: p.Kind, ID: p.ID}}, Live: p.Live}
		all = slices.DeleteFunc(all, func(u domain.BucketUsage) bool { return u.Compare(last) <= 0 })
	}
	if len(all) <= size {
		return all, "", nil
	}
	all = all[:size]
	last := all[size-1]
	next, err := json.Marshal(position{last.Live, last.Kind, last.ID})
	return all, s.pages.seal(b, string(next)), err
}
