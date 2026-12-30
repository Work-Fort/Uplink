// SPDX-License-Identifier: Apache-2.0

package ses

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptrace"
	"regexp"
	"sync/atomic"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/sesv2"
	"github.com/aws/aws-sdk-go-v2/service/sesv2/types"

	"github.com/Work-Fort/Uplink/internal/domain"
	"github.com/Work-Fort/Uplink/internal/infra/mailmime"
)

const (
	// maxFiles keeps a message below SES's 40 MB, which are after Base64.
	maxFiles = 28 << 20
	// maxRecipients is SES's limit for one message.
	maxRecipients = 50
	// tagKey is the tag with the IdempotencyKey. Events repeat it.
	tagKey = "uplink_submission"
)

var (
	tagValue = regexp.MustCompile(`^[A-Za-z0-9_-]{1,256}$`)
	sentID   = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
)

// IdempotencyWindow implements domain.Submitter. SES has no idempotency keys, so
// no call is ever repeated. The events of a message find a lost answer.
func (*Adapter) IdempotencyWindow() time.Duration { return 0 }

// Submit implements domain.Submitter.
func (a *Adapter) Submit(ctx context.Context, account domain.Account, m domain.OutgoingMessage) (domain.SubmitResult, error) {
	var none domain.SubmitResult
	c, err := read(account.Credential)
	if err != nil {
		return none, fmt.Errorf("%w: %w", domain.ErrRejected, err)
	}
	if !tagValue.MatchString(m.IdempotencyKey) || len(m.Recipients) == 0 || len(m.Recipients) > maxRecipients {
		return none, domain.ErrRejected
	}
	raw, err := mailmime.Compose(ctx, m, mailmime.Outgoing{Now: a.now(), MaxFiles: maxFiles})
	if err != nil {
		return none, a.notSent(err)
	}
	keys := a.keys(account, c)
	if _, err := keys.Retrieve(ctx); err != nil {
		return none, a.notSent(a.clean(err))
	}
	in := &sesv2.SendEmailInput{Content: &types.EmailContent{Raw: &types.RawMessage{Data: raw}}, Destination: &types.Destination{},
		EmailTags: []types.MessageTag{{Name: ptr(tagKey), Value: &m.IdempotencyKey}}}
	if c.ConfigurationSet != "" {
		in.ConfigurationSetName = &c.ConfigurationSet
	}
	for _, r := range m.Recipients {
		to := &in.Destination.BccAddresses
		switch r.Header {
		case domain.HeaderTo:
			to = &in.Destination.ToAddresses
		case domain.HeaderCc:
			to = &in.Destination.CcAddresses
		}
		*to = append(*to, r.Address)
	}
	// Without a connection SES surely has nothing. After that it may.
	var connected atomic.Bool
	traced := httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { connected.Store(true) }})
	out, err := a.api(keys, c).SendEmail(traced, in)
	if err != nil {
		err = a.clean(err)
		var p *problem
		switch {
		case errors.As(err, &p) && p.status >= 400 && p.status < 500 && p.status != http.StatusRequestTimeout, !connected.Load():
			return none, a.notSent(err)
		}
		return none, err
	}
	if out.MessageId == nil || !sentID.MatchString(*out.MessageId) {
		return none, errors.New("amazon's answer has no message ID")
	}
	return domain.SubmitResult{ProviderMessageID: *out.MessageId}, nil
}

func ptr[T any](v T) *T { return &v }

// notSent says of an error from before SES took anything whether to try again.
func (a *Adapter) notSent(err error) error {
	var p *problem
	var throttled *domain.ThrottledError
	switch {
	case errors.Is(err, domain.ErrRejected), errors.As(err, &throttled):
		return err
	case errors.As(err, &p) && p.status < 500:
		return fmt.Errorf("%w: %w", domain.ErrRejected, err)
	}
	return &domain.ThrottledError{Until: a.now().Add(unreachable)}
}
