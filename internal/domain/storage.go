// SPDX-License-Identifier: Apache-2.0

package domain

import (
	"cmp"
	"context"
	"math"
	"slices"
	"time"
)

// The kinds of storage buckets.
const (
	BucketMailbox    = "mailbox"
	BucketQuarantine = "quarantine"
)

// BucketRef names a storage bucket.
type BucketRef struct{ Kind, ID string }

// StoredBytes is one distinct object, with each bucket that refers to it once.
type StoredBytes struct {
	Bytes   int64
	Buckets []BucketRef
}

// StorageStore reads what is stored.
type StorageStore interface {
	// StoredObjects calls each for every distinct live object.
	StoredObjects(ctx context.Context, each func(StoredBytes)) error
	// PendingGarbage is the size of the objects that wait for their deletion, or
	// nil when it isn't known.
	PendingGarbage(ctx context.Context, now time.Time) (*int64, error)
}

// BucketView is a bucket that a caller may see. Reclaim says that they may also
// learn what cleaning it up would free.
type BucketView struct {
	BucketRef
	Name    string
	Reclaim bool
}

// BucketUsage is what a bucket uses. A nil count is unknown or withheld.
type BucketUsage struct {
	BucketView
	Live        *int64
	Reclaimable *int64
}

// StorageUsage is what one caller sees. A nil count is unknown.
type StorageUsage struct {
	AsOf        time.Time
	Total       *int64 // of the whole Fort, for callers who may see it
	VisibleLive *int64
	Buckets     []BucketUsage // the largest first
}

// sum adds sizes. It is unknown, and stays so, when they don't fit.
type sum struct {
	n    int64
	lost bool
}

func (s *sum) add(n int64) {
	if n < 0 || s.n > math.MaxInt64-n {
		s.lost = true
	}
	if !s.lost {
		s.n += n
	}
}

func (s sum) known() *int64 {
	if s.lost {
		return nil
	}
	return &s.n
}

// StorageCount adds objects up for one caller, each once.
type StorageCount struct {
	views          map[BucketRef]*bucketCount
	total, visible sum
}

type bucketCount struct {
	BucketView
	live, reclaim sum
}

// NewStorageCount starts a count with the buckets that the caller may see.
func NewStorageCount(views []BucketView) *StorageCount {
	c := &StorageCount{views: map[BucketRef]*bucketCount{}}
	for _, v := range views {
		c.views[v.BucketRef] = &bucketCount{BucketView: v}
	}
	return c
}

// Add counts one object.
func (c *StorageCount) Add(o StoredBytes) {
	if len(o.Buckets) == 0 {
		return
	}
	c.total.add(o.Bytes)
	seen := false
	for _, ref := range o.Buckets {
		b := c.views[ref]
		if b == nil {
			continue
		}
		seen = true
		b.live.add(o.Bytes)
		// Decided from the permission alone, before any reference is looked at.
		if b.Reclaim && len(o.Buckets) == 1 {
			b.reclaim.add(o.Bytes)
		}
	}
	if seen {
		c.visible.add(o.Bytes)
	}
}

// Usage returns the result.
func (c *StorageCount) Usage() StorageUsage {
	u := StorageUsage{Total: c.total.known(), VisibleLive: c.visible.known()}
	for _, b := range c.views {
		one := BucketUsage{BucketView: b.BucketView, Live: b.live.known()}
		if b.Reclaim {
			one.Reclaimable = b.reclaim.known()
		}
		u.Buckets = append(u.Buckets, one)
	}
	slices.SortFunc(u.Buckets, BucketUsage.Compare)
	return u
}

// Compare orders buckets: the largest first, unknown ones last, then by kind and ID.
func (b BucketUsage) Compare(o BucketUsage) int {
	size := func(n *int64) int64 {
		if n == nil {
			return -1
		}
		return *n
	}
	return cmp.Or(cmp.Compare(size(o.Live), size(b.Live)), cmp.Compare(b.Kind, o.Kind), cmp.Compare(b.ID, o.ID))
}
