// SPDX-License-Identifier: Apache-2.0

package mailgun

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Work-Fort/Uplink/internal/domain"
)

// The events about sent mail.
const (
	evDelivered  = "delivered"
	evFailed     = "failed"
	evComplained = "complained"
)

const (
	pageSize = 100 // the most that Mailgun has
	maxPages = 10
)

// DeliveryHint implements domain.DeliveryProver.
func (*Adapter) DeliveryHint(payload []byte) (domain.DeliveryHint, error) {
	var h hint
	if json.Unmarshal(payload, &h) != nil || h.EventID == "" || bare(h.MessageID) == "" {
		return domain.DeliveryHint{}, errAnswer
	}
	out := domain.DeliveryHint{EventID: h.EventID, ProviderMessageID: h.MessageID}
	if key, _, _ := strings.Cut(h.MessageID, "@"); submissionKey.MatchString(key) {
		out.IdempotencyKey = key
	}
	return out, nil
}

type (
	logValue struct {
		Label string `json:"label"`
		Value string `json:"value"`
	}
	logFilter struct {
		Attribute  string     `json:"attribute"`
		Comparator string     `json:"comparator"`
		Values     []logValue `json:"values"`
	}
	logQuery struct {
		Start  string   `json:"start"`
		End    string   `json:"end"`
		Events []string `json:"events"`
		Filter struct {
			And []logFilter `json:"AND"`
		} `json:"filter"`
		Subaccounts bool `json:"include_subaccounts"`
		Pagination  struct {
			Sort  string `json:"sort"`
			Token string `json:"token,omitempty"`
			Limit int    `json:"limit"`
		} `json:"pagination"`
	}
)

func equals(attribute, value string) logFilter {
	return logFilter{attribute, "=", []logValue{{value, value}}}
}

type logItem struct {
	ID        string `json:"id"`
	Event     string `json:"event"`
	Timestamp string `json:"@timestamp"`
	Domain    struct {
		Name string `json:"name"`
	} `json:"domain"`
	Recipient string `json:"recipient"`
	Severity  string `json:"severity"`
	Reason    string `json:"reason"`
	Status    struct {
		BounceType string `json:"bounce-type"`
	} `json:"delivery-status"`
	Message struct {
		Headers struct {
			ID string `json:"message-id"`
		} `json:"headers"`
	} `json:"message"`
	Flags struct {
		Authenticated bool `json:"is-authenticated"`
		Routed        bool `json:"is-routed"`
		Test          bool `json:"is-test-mode"`
		SystemTest    bool `json:"is-system-test"`
	} `json:"flags"`
}

// ProveDeliveries implements domain.DeliveryProver, with the Logs API. Every answer
// is checked again here, whatever the filter was.
func (a *Adapter) ProveDeliveries(ctx context.Context, account domain.Account, q domain.DeliveryQuery) ([]domain.ProvenDelivery, error) {
	c, err := read(account.Credential)
	if err != nil {
		return nil, err
	}
	id := q.ProviderMessageID
	if id == "" { // no answer had it, but it was sent with this one
		id = sentAs(q.IdempotencyKey, q.Domain)
	}
	if bare(id) != id {
		return nil, errAnswer
	}
	in := logQuery{Start: q.Since.UTC().Format(time.RFC1123Z), End: q.Until.UTC().Format(time.RFC1123Z), Events: []string{evDelivered, evFailed, evComplained}}
	in.Filter.And = []logFilter{equals("domain", q.Domain), equals("message_id", id)}
	// The newest first, as those are the ones that are waited for.
	in.Pagination.Sort, in.Pagination.Limit = "timestamp:desc", pageSize
	var out []domain.ProvenDelivery
	for range maxPages {
		body, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		req, err := a.request(ctx, c, http.MethodPost, "/v1/analytics/logs", bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		var page struct {
			Items      []logItem `json:"items"`
			Pagination struct {
				Next string `json:"next"`
			} `json:"pagination"`
		}
		if err := a.do(req, &page, maxAnswer); err != nil {
			return nil, err
		}
		for _, i := range page.Items {
			if p, ok := i.proves(q, id); ok {
				out = append(out, p)
			}
		}
		if len(page.Items) < pageSize || page.Pagination.Next == "" || page.Pagination.Next == in.Pagination.Token {
			break
		}
		in.Pagination.Token = page.Pagination.Next
	}
	slices.SortStableFunc(out, func(x, y domain.ProvenDelivery) int { return x.OccurredAt.Compare(y.OccurredAt) })
	return out, nil
}

// proves says whether the item is clearly about the message that Uplink sent, and
// not about one that somebody sent in with the same Message-ID and a route passed on.
func (i logItem) proves(q domain.DeliveryQuery, id string) (p domain.ProvenDelivery, ok bool) {
	at, err := time.Parse(time.RFC3339Nano, i.Timestamp)
	if err != nil {
		at, err = time.Parse(time.RFC1123Z, i.Timestamp)
	}
	recipient := claimed(i.Recipient)
	f := i.Flags
	if err != nil || at.Before(q.Since) || at.After(q.Until) || !eventID.MatchString(i.ID) || recipient == "" ||
		!strings.EqualFold(i.Domain.Name, q.Domain) || bare(i.Message.Headers.ID) != id || f.Routed || f.Test || f.SystemTest {
		return p, false
	}
	p = domain.ProvenDelivery{ID: i.ID, DeliveryEvent: domain.DeliveryEvent{ProviderMessageID: id, Recipients: []string{recipient}, OccurredAt: at.UTC()}}
	switch i.Event {
	case evDelivered:
		p.State = domain.RecipientDelivered
	case evComplained: // the recipient's provider reports it, so nobody signed in for it
		p.State, p.Suppress = domain.RecipientComplained, domain.SuppressedComplaint
		return p, true
	case evFailed:
		switch i.Severity {
		case "temporary":
			p.State = domain.RecipientDeferred
		case "permanent":
			p.State, p.Suppress = domain.RecipientBounced, i.suppression()
		default:
			return p, false
		}
	default:
		return p, false
	}
	return p, f.Authenticated
}

// suppression says whether a permanent failure is for good. Mailgun also gives up on
// a server that was away for long or that blocks the sender, and on addresses that
// it doesn't send to itself.
func (i logItem) suppression() domain.SuppressionReason {
	switch i.Reason {
	case "suppress-complaint":
		return domain.SuppressedComplaint
	case "old", "espblock", "suppress-unsubscribe":
		return ""
	}
	if strings.EqualFold(i.Status.BounceType, "soft") {
		return ""
	}
	return domain.SuppressedHardBounce
}
