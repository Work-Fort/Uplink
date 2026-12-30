// SPDX-License-Identifier: Apache-2.0

package resend

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/Work-Fort/Uplink/internal/domain"
)

const (
	domainsPath    = "/domains"
	maxDomainPages = 20
)

type resendDomain struct {
	ID           string
	Name         string
	Status       string
	Capabilities struct{ Sending, Receiving string }
	Records      []struct {
		Record, Name, Type, Value, Status string
		Priority                          *int32
	}
}

func status(s string) domain.VerificationStatus {
	switch s {
	case "verified":
		return domain.StatusVerified
	case "failed", "partially_failed":
		return domain.StatusFailed
	case "not_started":
		return domain.StatusUnverified
	}
	return domain.StatusPending
}

// VerifyDomain implements domain.DomainVerifier. It says whether the DNS records
// are there. For inbound that proves nothing of the envelope, and Uplink doesn't
// take it as such.
func (a *Adapter) VerifyDomain(ctx context.Context, account domain.Account, name string, direction domain.Direction) (domain.DomainCheck, error) {
	found, err := a.findDomain(ctx, account, name)
	if err != nil {
		return domain.DomainCheck{}, err
	}
	if found == "" {
		return domain.DomainCheck{Status: domain.StatusFailed}, nil // the account doesn't have it
	}
	path := domainsPath + "/" + url.PathEscape(found)
	var d resendDomain
	if err := a.call(ctx, account.Credential, http.MethodGet, path, nil, nil, &d, maxAnswer); err != nil {
		return domain.DomainCheck{}, err
	}
	out := check(d, name, direction)
	if out.Status != domain.StatusVerified {
		// Resend looks at the records again. The next check sees the result.
		var ignored struct{}
		err := a.call(ctx, account.Credential, http.MethodPost, path+"/verify", nil, struct{}{}, &ignored, maxAnswer)
		var refused *apiError
		if err != nil && !errors.As(err, &refused) {
			return domain.DomainCheck{}, err
		}
	}
	return out, nil
}

func (a *Adapter) findDomain(ctx context.Context, account domain.Account, name string) (id string, err error) {
	query := url.Values{"limit": {"100"}}
	for range maxDomainPages {
		var list struct {
			HasMore bool `json:"has_more"`
			Data    []resendDomain
		}
		if err := a.call(ctx, account.Credential, http.MethodGet, domainsPath+"?"+query.Encode(), nil, nil, &list, maxAnswer); err != nil {
			return "", err
		}
		for _, d := range list.Data {
			if strings.EqualFold(d.Name, name) {
				return d.ID, nil
			}
		}
		if !list.HasMore || len(list.Data) == 0 {
			return "", nil
		}
		query.Set("after", list.Data[len(list.Data)-1].ID)
	}
	return "", nil
}

// check picks what a direction needs. An outbound domain can be ready while its
// receiving isn't, and the other way round.
func check(d resendDomain, name string, direction domain.Direction) domain.DomainCheck {
	out := domain.DomainCheck{Status: domain.StatusPending}
	enabled := d.Capabilities.Sending
	if direction == domain.Inbound {
		enabled = d.Capabilities.Receiving
	}
	failed, verified := false, 0
	for _, r := range d.Records {
		sending := r.Record == "SPF" || r.Record == "DKIM"
		receiving := strings.HasPrefix(r.Record, "Receiving")
		if direction == domain.Outbound && !sending || direction == domain.Inbound && !receiving {
			continue
		}
		one := domain.DNSRecord{Type: r.Type, Name: r.Name, Value: r.Value, Priority: r.Priority, Status: status(r.Status)}
		// Names are below the registered domain, unless they are complete.
		if n := strings.ToLower(strings.TrimSuffix(r.Name, ".")); n == "" || n == "@" {
			one.Name = name
		} else if n != name && !strings.HasSuffix(n, "."+name) {
			one.Name = n + "." + name
		}
		out.Records = append(out.Records, one)
		failed = failed || one.Status == domain.StatusFailed
		if one.Status == domain.StatusVerified {
			verified++
		}
	}
	switch {
	case enabled != "enabled", failed:
		out.Status = domain.StatusFailed
	case d.Status == "verified" && direction == domain.Outbound, len(out.Records) > 0 && verified == len(out.Records):
		out.Status = domain.StatusVerified
	}
	return out
}
