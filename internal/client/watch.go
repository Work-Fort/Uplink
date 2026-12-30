// SPDX-License-Identifier: Apache-2.0

package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	uplinkv1 "github.com/Work-Fort/Proto/gen/go/workfort/uplink/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/coder/websocket"
)

// Watch gives each event of a mailbox to got, until ctx ends or got fails, whose
// error it returns. The stream is a WebSocket.
func (c *Client) Watch(ctx context.Context, q *uplinkv1.StreamMailboxEventsRequest, got func(*uplinkv1.MailboxEvent) error) error {
	header := http.Header{}
	c.sign(header)
	opening, cancel := context.WithTimeout(ctx, callTimeout)
	conn, res, err := websocket.Dial(opening, c.base+path("events", "stream")+query(q), &websocket.DialOptions{HTTPClient: c.api, HTTPHeader: header})
	cancel()
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if res != nil && res.StatusCode != http.StatusSwitchingProtocols {
			raw, _ := io.ReadAll(res.Body) // the start of it, which Dial has read
			return c.refusal(res.StatusCode, raw)
		}
		return fmt.Errorf("Uplink doesn't answer: %w", bare(err)) //nolint:staticcheck // a name
	}
	defer conn.CloseNow() //nolint:errcheck // closed already, or gone
	alive, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	go func() { // or a connection that is gone would look quiet
		ping := time.NewTicker(30 * time.Second)
		defer ping.Stop()
		for {
			select {
			case <-alive.Done():
				return
			case <-ping.C:
				limited, done := context.WithTimeout(alive, 15*time.Second)
				err := conn.Ping(limited)
				done()
				if err != nil {
					stop(errors.New("the connection was lost"))
					return
				}
			}
		}
	}()
	for {
		_, raw, err := conn.Read(alive)
		if err != nil {
			switch status := websocket.CloseStatus(err); {
			case ctx.Err() != nil:
				return ctx.Err()
			case alive.Err() != nil:
				return context.Cause(alive)
			case status == websocket.StatusPolicyViolation:
				return errors.New("Uplink ended the stream: you may no longer read this mailbox, or your sign-in expired") //nolint:staticcheck // a name
			case status == websocket.StatusGoingAway:
				return errors.New("Uplink ended the stream: it is stopping") //nolint:staticcheck // a name
			}
			return errors.New("the connection was lost")
		}
		var e uplinkv1.MailboxEvent
		if wire.Unmarshal(raw, &e) != nil {
			return errors.New("Uplink sent something that is no event") //nolint:staticcheck // a name
		}
		if err := got(&e); err != nil {
			_ = conn.Close(websocket.StatusNormalClosure, "")
			return err
		}
	}
}
