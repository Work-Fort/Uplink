// SPDX-License-Identifier: Apache-2.0

package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	uplinkv1 "github.com/Work-Fort/Proto/gen/go/workfort/uplink/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/coder/websocket"

	"github.com/Work-Fort/Uplink/internal/app"
	"github.com/Work-Fort/Uplink/internal/domain"
)

const (
	streamPath  = "/v1/events/stream"
	prefixEvent = "MAILBOX_EVENT_KIND_"
	// sendTimeout is how long a client may take for one event, and pingEvery how
	// soon one that is gone is noticed.
	sendTimeout = 10 * time.Second
	pingEvery   = 30 * time.Second
)

func toEvent(e app.EventView) *uplinkv1.MailboxEvent {
	return &uplinkv1.MailboxEvent{EventId: e.Cursor, MailboxId: e.MailboxID, ResourceId: e.ResourceID, Revision: e.Revision, OccurredAt: stamp(e.OccurredAt),
		Kind: enum[uplinkv1.MailboxEventKind](uplinkv1.MailboxEventKind_value, prefixEvent, string(e.Kind))}
}

func (s *server) eventRoutes() {
	s.handle("GET /v1/events", func(r *http.Request, by domain.Caller) (answer, error) {
		var q uplinkv1.ListMailboxEventsRequest
		if err := readQuery(r, &q); err != nil {
			return answer{}, err
		}
		found, next, err := s.Events.List(r.Context(), by, q.MailboxId, q.AfterCursor, q.Limit)
		if err != nil {
			return answer{}, err
		}
		out := &uplinkv1.ListMailboxEventsResponse{NextCursor: next}
		for _, e := range found {
			out.Events = append(out.Events, toEvent(e))
		}
		return ok(out)
	})
	s.mux.HandleFunc("GET "+streamPath, s.stream)
}

// stream sends the events of a mailbox over a WebSocket.
func (s *server) stream(w http.ResponseWriter, r *http.Request) {
	s.streams.Add(1)
	defer s.streams.Done()
	var q uplinkv1.StreamMailboxEventsRequest
	by, err := s.caller(r)
	if err == nil {
		err = readQuery(r, &q)
	}
	var stream *app.Stream
	if err == nil {
		opening, cancel := context.WithTimeout(r.Context(), requestTimeout)
		stream, err = s.Events.Open(opening, by, q.MailboxId, q.AfterCursor)
		cancel()
	}
	if err != nil {
		refuse(w, r, err)
		return
	}
	// A web page can't add a token to a request, but the browser adds a certificate
	// to that of any page. So only then the origin counts.
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: r.Header.Get("Authorization") != ""})
	if err != nil {
		return // it has answered
	}
	defer conn.CloseNow() //nolint:errcheck // closed already, or gone
	// Clients have nothing to say. The reader goes on after cancel, for the
	// client's answer to the close.
	ctx, cancel := context.WithCancel(conn.CloseRead(context.WithoutCancel(r.Context())))
	defer cancel()
	go func() {
		ping := time.NewTicker(pingEvery)
		defer ping.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-s.Stopping:
				cancel()
				return
			case <-ping.C:
				limited, done := context.WithTimeout(ctx, sendTimeout)
				if conn.Ping(limited) != nil {
					cancel()
				}
				done()
			}
		}
	}()
	// The token is checked again too, as it can expire.
	err = stream.Run(ctx, func() (domain.Caller, error) { return s.caller(r) }, func(e app.EventView) error {
		body, err := wire.Marshal(toEvent(e))
		if err != nil {
			return err
		}
		limited, done := context.WithTimeout(ctx, sendTimeout)
		defer done()
		return conn.Write(limited, websocket.MessageText, body)
	})
	switch {
	case ctx.Err() != nil:
		_ = conn.Close(websocket.StatusGoingAway, "")
	case errors.Is(err, domain.ErrPermissionDenied), errors.Is(err, domain.ErrNotFound), errors.Is(err, domain.ErrUnauthenticated):
		_ = conn.Close(websocket.StatusPolicyViolation, "") // why isn't told
	default:
		slog.Warn("an event stream failed", "err", err)
		_ = conn.Close(websocket.StatusTryAgainLater, "")
	}
}

func (s *server) storageRoutes() {
	s.handle("GET /v1/storage/usage", func(r *http.Request, by domain.Caller) (answer, error) {
		var q commonv1.GetStorageUsageRequest
		if err := readQuery(r, &q); err != nil {
			return answer{}, err
		}
		u, err := s.Storage.Usage(r.Context(), by, q.BucketKind, app.PageRequest{Size: q.PageSize, Token: q.PageToken})
		if err != nil {
			return answer{}, err
		}
		return ok(toStorage(u))
	})
}

func toStorage(u app.StorageReport) *commonv1.StorageUsage {
	out := &commonv1.StorageUsage{Service: domain.ServiceName, AsOf: stamp(u.AsOf), FortTotalsWithheld: !u.Totals, VisibleLiveBytes: u.VisibleLive, NextPageToken: u.Next}
	if u.Totals {
		out.FortTotals = &commonv1.StorageTotals{LiveBytes: u.Total, PendingGcBytes: u.PendingGC}
		out.Incomplete = u.Total == nil
	}
	for _, b := range u.Buckets {
		out.Buckets = append(out.Buckets, &commonv1.StorageBucket{Kind: b.Kind, Id: b.ID, Name: b.Name, LiveBytes: b.Live, EstimatedReclaimableBytes: b.Reclaimable})
		out.Incomplete = out.Incomplete || b.Live == nil
	}
	if out.Incomplete {
		// Only sums that don't fit in the type are unknown.
		out.IncompleteReason = commonv1.StorageIncompleteReason_STORAGE_INCOMPLETE_REASON_NOT_MEASURED
	}
	return out
}
