// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/Work-Fort/Uplink/internal/domain"
)

// missingObjects is the object store of an Uplink without one.
type missingObjects struct{}

func orMissing(o domain.ObjectStore) domain.ObjectStore {
	if o == nil {
		return missingObjects{}
	}
	return o
}

var errNoObjects = fmt.Errorf("%w: no file storage is set up", domain.ErrUnavailable)

func (missingObjects) SignUpload(context.Context, string, domain.StoredObject, time.Time) (domain.SignedUpload, error) {
	return domain.SignedUpload{}, errNoObjects
}

func (missingObjects) SignDownload(context.Context, domain.StoredObject, time.Time) (string, error) {
	return "", errNoObjects
}

func (missingObjects) Pin(context.Context, string, string, int64, string) (string, error) {
	return "", errNoObjects
}

func (missingObjects) Put(context.Context, string, []byte) (string, error) { return "", errNoObjects }

func (missingObjects) Open(context.Context, string, string) (io.ReadCloser, error) {
	return nil, errNoObjects
}

func (missingObjects) Delete(context.Context, string, string) error { return errNoObjects }

const (
	sweepEvery = time.Minute
	sweepBatch = 100
	// eventLifetime is how long a cursor is good for at least.
	eventLifetime = 30 * 24 * time.Hour
)

// Sweeper removes what is past its time, and the objects that nothing refers to.
type Sweeper struct {
	garbage domain.GarbageStore
	objects domain.ObjectStore
	now     func() time.Time
}

// NewSweeper returns a Sweeper.
func NewSweeper(garbage domain.GarbageStore, objects domain.ObjectStore, now func() time.Time) *Sweeper {
	return &Sweeper{garbage, orMissing(objects), now}
}

// Run sweeps until ctx ends.
func (s *Sweeper) Run(ctx context.Context) {
	every(ctx, sweepEvery, nil, func() {
		if err := s.Sweep(ctx); err != nil && ctx.Err() == nil {
			slog.Error("cleaning up failed; it is tried again", "err", err)
		}
	})
}

// Sweep does it once. An object that can't be deleted now stays in the garbage.
func (s *Sweeper) Sweep(ctx context.Context) error {
	now := s.now()
	if err := s.garbage.Expire(ctx, now, now.Add(-eventLifetime)); err != nil {
		return err
	}
	for {
		found, err := s.garbage.Garbage(ctx, now, sweepBatch)
		if err != nil {
			return err
		}
		for _, g := range found {
			if err := s.objects.Delete(ctx, g.ObjectKey, g.ObjectVersion); err != nil {
				return err
			}
			if err := s.garbage.Collected(ctx, g.ObjectKey); err != nil {
				return err
			}
		}
		if len(found) < sweepBatch {
			return nil
		}
	}
}

// every runs do now, then after each interval or wake, until ctx ends.
func every(ctx context.Context, interval time.Duration, wake <-chan struct{}, do func()) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		do()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-wake:
		}
	}
}
