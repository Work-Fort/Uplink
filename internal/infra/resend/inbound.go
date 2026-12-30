// SPDX-License-Identifier: Apache-2.0

package resend

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/mail"
	"net/url"
	"strings"

	"github.com/Work-Fort/Uplink/internal/domain"
	"github.com/Work-Fort/Uplink/internal/infra/mailmime"
)

const (
	maxRaw = 40 << 20
	// maxDescription is for the JSON of a message. One with more has a body over
	// the limits.
	maxDescription = 16 << 20
)

// bare takes the address out of "Name <address>".
func bare(s string) string {
	if a, err := mail.ParseAddress(s); err == nil {
		return a.Address
	}
	return s
}

type received struct {
	ID string
	named
	Authentication *struct{ SPF, DKIM, DMARC string }
	Raw            *struct {
		DownloadURL string `json:"download_url"`
	}
}

// signal is a result as the contract has it. Resend's "gray" is several of them.
func signal(s string) string {
	if s == "pass" || s == "fail" {
		return s
	}
	return ""
}

// FetchInbound implements domain.InboundWebhookHandler. The message is always
// AMBIGUOUS_UNPROVEN: nothing that Resend documents is the SMTP envelope. Only a
// proof with "uplink probe-resend-envelope" could change that, in this function.
//
// With an error it returns what is known without the content.
func (a *Adapter) FetchInbound(ctx context.Context, account domain.Account, payload []byte) (domain.InboundMessage, error) {
	var n notice
	if json.Unmarshal(payload, &n) != nil || !emailID.MatchString(n.EmailID) {
		return domain.InboundMessage{}, errAnswer
	}
	m := domain.InboundMessage{ProviderMessageID: n.EmailID, Provenance: domain.AmbiguousUnproven, Claimed: n.Claimed}
	unreadable := func() (domain.InboundMessage, error) {
		return domain.InboundMessage{ProviderMessageID: m.ProviderMessageID, Provenance: m.Provenance, Claimed: m.Claimed, SizeBytes: m.SizeBytes, Unreadable: true}, nil
	}
	var r received
	// The ID is all that is taken from the event. With cid, images aren't in the
	// HTML once more.
	err := a.call(ctx, account.Credential, http.MethodGet, "/emails/receiving/"+url.PathEscape(n.EmailID)+"?html_format=cid", nil, nil, &r, maxDescription)
	var refused *apiError
	switch {
	case errors.Is(err, errTooLong):
		return unreadable()
	case errors.As(err, &refused) && (refused.status == http.StatusNotFound || refused.name == "email_above_quota"):
		return unreadable() // it stays so
	case err != nil:
		return m, err
	case r.ID != n.EmailID:
		return m, errAnswer
	}
	m.Claimed = append(m.Claimed[:len(m.Claimed):len(m.Claimed)], r.claims()...)
	if r.Raw == nil || r.Raw.DownloadURL == "" {
		return unreadable() // the limits can't be checked without it
	}
	raw, err := a.download(ctx, r.Raw.DownloadURL)
	if errors.Is(err, errTooLong) {
		m.SizeBytes = maxRaw + 1
		return unreadable()
	} else if err != nil {
		return m, err
	}
	m.SizeBytes = int64(len(raw))
	if mailmime.Parse(raw, &m) != nil {
		return unreadable()
	}
	if auth := r.Authentication; auth != nil {
		m.Content.SPF, m.Content.DKIM, m.Content.DMARC = signal(auth.SPF), signal(auth.DKIM), signal(auth.DMARC)
	}
	return m, nil
}

var errHost = errors.New("resend's link is to an unknown host")

// download follows a link from an answer of the API, never one from an event. It
// goes only to Resend's own hosts, and without the key.
func (a *Adapter) download(ctx context.Context, link string) ([]byte, error) {
	u, err := url.Parse(link)
	if err != nil || u.Scheme != "https" || u.User != nil || !a.known(u.Hostname()) {
		return nil, errHost
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
	if err != nil {
		return nil, errHost
	}
	req.Header.Set("User-Agent", "uplink")
	res, err := a.client.Do(req)
	if err != nil {
		return nil, unnamed(err)
	}
	defer res.Body.Close() //nolint:errcheck // only read
	if res.StatusCode != http.StatusOK {
		return nil, &apiError{status: res.StatusCode}
	}
	if res.ContentLength > maxRaw {
		return nil, errTooLong
	}
	return readAll(res.Body, maxRaw)
}

func (a *Adapter) known(host string) bool {
	host = strings.ToLower(host)
	for _, h := range a.hosts {
		if host == h || strings.HasSuffix(host, "."+h) {
			return true
		}
	}
	return false
}
