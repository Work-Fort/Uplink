// SPDX-License-Identifier: Apache-2.0

package mailgun

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Work-Fort/Uplink/internal/domain"
	"github.com/Work-Fort/Uplink/internal/infra/mailmime"
)

const (
	// maxFiles keeps a message below Mailgun's 25 MB, which are after Base64.
	maxFiles = 18 << 20
	// maxRecipients is Mailgun's limit for one call.
	maxRecipients = 1000
	// unreachable is for how long to wait when Mailgun can't be reached at all.
	unreachable = time.Minute
)

var (
	submissionKey = regexp.MustCompile(`^[A-Za-z0-9_-]{1,256}$`)
	messageID     = regexp.MustCompile(`^[^<>\s@]{1,512}@[^<>\s@]{1,255}$`)
)

// bare takes the brackets off a Message-ID, as the logs have it. It is "" when it
// isn't one.
func bare(id string) string {
	id = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(id), "<"), ">")
	if !messageID.MatchString(id) {
		return ""
	}
	return id
}

// sentAs is the Message-ID of a submission.
func sentAs(key, sendingDomain string) string { return key + "@" + sendingDomain }

// IdempotencyWindow implements domain.Submitter. Mailgun has no idempotency keys, so
// no call is ever repeated. Its logs find a lost answer.
func (*Adapter) IdempotencyWindow() time.Duration { return 0 }

// Submit implements domain.Submitter. Nothing of Uplink but the Message-ID is sent
// along: Mailgun would show its variables to the recipients.
func (a *Adapter) Submit(ctx context.Context, account domain.Account, m domain.OutgoingMessage) (domain.SubmitResult, error) {
	var none domain.SubmitResult
	c, err := read(account.Credential)
	if err != nil {
		return none, fmt.Errorf("%w: %w", domain.ErrRejected, err)
	}
	_, name, err := domain.NormalizeAddress("from", m.Content.From.Address)
	if err != nil || !submissionKey.MatchString(m.IdempotencyKey) || len(m.Recipients) == 0 || len(m.Recipients) > maxRecipients {
		return none, domain.ErrRejected
	}
	raw, err := mailmime.Compose(ctx, m, mailmime.Outgoing{Now: a.now(), MaxFiles: maxFiles, MessageID: "<" + sentAs(m.IdempotencyKey, name) + ">"})
	if err != nil {
		return none, a.notSent(err)
	}
	body, kind, err := form(raw, m.Recipients)
	if err != nil {
		return none, a.notSent(err)
	}
	// Without a connection Mailgun surely has nothing. After that it may.
	var connected atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { connected.Store(true) }})
	req, err := a.request(ctx, c, http.MethodPost, "/v3/"+url.PathEscape(name)+"/messages.mime", body)
	if err != nil {
		return none, a.notSent(err)
	}
	req.Header.Set("Content-Type", kind)
	var out struct{ ID string }
	if err := a.do(req, &out, maxAnswer); err != nil {
		var refused *apiError
		var throttled *domain.ThrottledError
		switch {
		case errors.As(err, &throttled), !connected.Load():
			return none, a.notSent(err)
		case errors.As(err, &refused) && refused.status >= 400 && refused.status < 500 && refused.status != http.StatusRequestTimeout:
			return none, fmt.Errorf("%w: %w", domain.ErrRejected, err)
		}
		return none, err
	}
	id := bare(out.ID)
	if id == "" {
		return none, errAnswer
	}
	return domain.SubmitResult{ProviderMessageID: id}, nil
}

// form has the envelope, once for each recipient, next to the raw message.
func form(raw []byte, recipients []domain.Recipient) (*bytes.Buffer, string, error) {
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	seen := map[string]bool{}
	for _, r := range recipients {
		address, _, err := domain.NormalizeAddress("recipient", r.Address)
		if err != nil {
			return nil, "", domain.ErrRejected
		}
		if seen[address] {
			continue
		}
		seen[address] = true
		if err := w.WriteField("to", r.Address); err != nil {
			return nil, "", err
		}
	}
	p, err := w.CreateFormFile("message", "message.mime")
	if err == nil {
		_, err = p.Write(raw)
	}
	return &body, w.FormDataContentType(), errors.Join(err, w.Close())
}

// notSent says of an error from before Mailgun took anything whether to try again.
func (a *Adapter) notSent(err error) error {
	var throttled *domain.ThrottledError
	if errors.Is(err, domain.ErrRejected) || errors.As(err, &throttled) {
		return err
	}
	return &domain.ThrottledError{Until: a.now().Add(unreachable)}
}
