// SPDX-License-Identifier: Apache-2.0

package mailgun

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/Work-Fort/Uplink/internal/domain"
)

type record struct {
	Type     string `json:"record_type"`
	Name     string `json:"name"`
	Value    string `json:"value"`
	Priority string `json:"priority"`
	Valid    string `json:"valid"`
}

// VerifyDomain implements domain.DomainVerifier. It only reads: a domain that the
// account doesn't have isn't added. For inbound the records prove nothing of the
// envelope, and Uplink doesn't take them as such.
func (a *Adapter) VerifyDomain(ctx context.Context, account domain.Account, name string, direction domain.Direction) (domain.DomainCheck, error) {
	c, err := read(account.Credential)
	if err != nil {
		return domain.DomainCheck{}, err
	}
	req, err := a.request(ctx, c, http.MethodGet, "/v4/domains/"+url.PathEscape(name), nil)
	if err != nil {
		return domain.DomainCheck{}, err
	}
	var d struct {
		Domain struct {
			Name     string `json:"name"`
			State    string `json:"state"`
			Disabled bool   `json:"is_disabled"`
		} `json:"domain"`
		Sending   []record `json:"sending_dns_records"`
		Receiving []record `json:"receiving_dns_records"`
	}
	err = a.do(req, &d, maxAnswer)
	var refused *apiError
	switch {
	case errors.As(err, &refused) && refused.status == http.StatusNotFound:
		return domain.DomainCheck{Status: domain.StatusFailed}, nil
	case err != nil:
		return domain.DomainCheck{}, err
	case !strings.EqualFold(d.Domain.Name, name):
		return domain.DomainCheck{}, errAnswer
	}
	needed := d.Sending
	if direction == domain.Inbound {
		needed = d.Receiving
	}
	out := domain.DomainCheck{Status: domain.StatusPending}
	verified := 0
	for _, r := range needed {
		one := domain.DNSRecord{Type: r.Type, Name: r.Name, Value: r.Value, Status: domain.StatusPending}
		if one.Name == "" { // as MX records have it
			one.Name = name
		}
		if n, err := strconv.ParseUint(r.Priority, 10, 16); err == nil {
			priority := int32(n)
			one.Priority = &priority
		}
		switch r.Valid {
		case "valid":
			one.Status = domain.StatusVerified
			verified++
		case "invalid":
			one.Status = domain.StatusFailed
		}
		out.Records = append(out.Records, one)
	}
	switch {
	case d.Domain.Disabled, d.Domain.State == "disabled":
		out.Status = domain.StatusFailed
	case d.Domain.State == "active" && len(needed) > 0 && verified == len(needed):
		out.Status = domain.StatusVerified
	}
	return out, nil
}
