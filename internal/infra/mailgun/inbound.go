// SPDX-License-Identifier: Apache-2.0

package mailgun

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
	// maxStored is for the raw message as a text in JSON.
	maxStored  = 64 << 20
	maxClaimed = 200
)

func readInbound(payload []byte) (h hint, err error) {
	if json.Unmarshal(payload, &h) != nil || !storageKey.MatchString(h.Key) {
		return hint{}, errAnswer
	}
	h.Domain, err = domain.NormalizeDomain("domain", h.Domain)
	return h, err
}

// InboundDomain implements domain.InboundHinter.
func (*Adapter) InboundDomain(payload []byte) (string, error) {
	h, err := readInbound(payload)
	return h.Domain, err
}

// recipients reads a list of addresses, or a text with one.
func recipients(raw json.RawMessage) (out []string) {
	var list []string
	if json.Unmarshal(raw, &list) != nil {
		var line string
		if json.Unmarshal(raw, &line) != nil {
			return nil
		}
		list = strings.Split(line, ",")
	}
	for _, one := range list[:min(len(list), maxClaimed)] {
		if a, err := mail.ParseAddress(one); err == nil {
			out = append(out, a.Address)
		}
	}
	return out
}

// FetchInbound implements domain.InboundWebhookHandler. The message comes from the
// API of the region, whatever link the webhook had. It is always
// AMBIGUOUS_UNPROVEN: Mailgun takes its recipients from the To header, and not from
// the SMTP envelope.
func (a *Adapter) FetchInbound(ctx context.Context, account domain.Account, payload []byte) (domain.InboundMessage, error) {
	h, err := readInbound(payload)
	if err != nil {
		return domain.InboundMessage{}, err
	}
	m := domain.InboundMessage{ProviderMessageID: h.Key, Provenance: domain.AmbiguousUnproven}
	if h.Recipient != "" {
		m.Claimed = []string{h.Recipient}
	}
	c, err := read(account.Credential)
	if err != nil {
		return m, err
	}
	req, err := a.request(ctx, c, http.MethodGet, "/v3/domains/"+url.PathEscape(h.Domain)+"/messages/"+url.PathEscape(h.Key), nil)
	if err != nil {
		return m, err
	}
	req.Header.Set("Accept", "message/rfc2822")
	var stored struct {
		Raw        string `json:"body-mime"`
		Recipients json.RawMessage
	}
	unreadable := func(size int64) (domain.InboundMessage, error) {
		return domain.InboundMessage{ProviderMessageID: m.ProviderMessageID, Provenance: m.Provenance, Claimed: m.Claimed, SizeBytes: size, Unreadable: true}, nil
	}
	err = a.do(req, &stored, maxStored)
	var refused *apiError
	switch {
	case errors.Is(err, errTooLong):
		return unreadable(maxRaw + 1)
	case errors.As(err, &refused) && refused.status == http.StatusNotFound:
		// It can come a little later. If it never does, nothing says that there was one.
		m.Claimed = nil
		return m, err
	case err != nil:
		return m, err
	case stored.Raw == "":
		return m, errAnswer
	}
	m.Claimed = append(m.Claimed, recipients(stored.Recipients)...)
	m.SizeBytes = int64(len(stored.Raw))
	if m.SizeBytes > maxRaw || mailmime.Parse([]byte(stored.Raw), &m) != nil {
		return unreadable(m.SizeBytes)
	}
	return m, nil
}
