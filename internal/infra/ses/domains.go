// SPDX-License-Identifier: Apache-2.0

package ses

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/aws/aws-sdk-go-v2/service/sesv2"
	"github.com/aws/aws-sdk-go-v2/service/sesv2/types"

	"github.com/Work-Fort/Uplink/internal/domain"
)

const spfInclude = "include:amazonses.com"

// VerifyDomain implements domain.DomainVerifier. A domain that the account doesn't
// have yet is added, as only then SES makes its DKIM records.
func (a *Adapter) VerifyDomain(ctx context.Context, account domain.Account, name string, direction domain.Direction) (domain.DomainCheck, error) {
	if direction != domain.Outbound {
		return domain.DomainCheck{}, domain.ErrUnsupported
	}
	c, err := read(account.Credential)
	if err != nil {
		return domain.DomainCheck{}, err
	}
	api := a.api(a.keys(account, c), c)
	look := func() (*sesv2.GetEmailIdentityOutput, *problem, error) {
		out, err := api.GetEmailIdentity(ctx, &sesv2.GetEmailIdentityInput{EmailIdentity: &name})
		err = a.clean(err)
		var p *problem
		errors.As(err, &p)
		return out, p, err
	}
	found, p, err := look()
	if p != nil && p.status == http.StatusNotFound {
		_, err := api.CreateEmailIdentity(ctx, &sesv2.CreateEmailIdentityInput{EmailIdentity: &name})
		var refused *problem
		if err = a.clean(err); errors.As(err, &refused) && refused.status == http.StatusForbidden {
			return domain.DomainCheck{Status: domain.StatusFailed}, nil // the keys may not add it
		} else if err != nil && (refused == nil || refused.code != "AlreadyExistsException") {
			return domain.DomainCheck{}, err
		}
		if found, _, err = look(); err != nil {
			return domain.DomainCheck{}, err
		}
	} else if err != nil {
		return domain.DomainCheck{}, err
	}
	return a.check(ctx, name, c.Region, found), nil
}

func (a *Adapter) check(ctx context.Context, name, region string, d *sesv2.GetEmailIdentityOutput) domain.DomainCheck {
	out := domain.DomainCheck{Status: domain.StatusPending}
	switch {
	case d.IdentityType != types.IdentityTypeDomain, d.VerificationStatus == types.VerificationStatusFailed:
		out.Status = domain.StatusFailed
	case d.VerifiedForSendingStatus:
		out.Status = domain.StatusVerified
	}
	// With a key of the account's own, SES has no records to tell.
	if k := d.DkimAttributes; k != nil && k.SigningAttributesOrigin != types.DkimSigningAttributesOriginExternal {
		zone := "dkim.amazonses.com"
		if k.SigningHostedZone != nil && *k.SigningHostedZone != "" {
			zone = *k.SigningHostedZone
		}
		for _, token := range k.Tokens {
			out.Records = append(out.Records, domain.DNSRecord{Type: "CNAME", Name: token + "._domainkey." + name, Value: token + "." + zone, Status: status(string(k.Status))})
		}
	}
	if f := d.MailFromAttributes; f != nil && f.MailFromDomain != nil && *f.MailFromDomain != "" {
		is := status(string(f.MailFromDomainStatus))
		return domain.DomainCheck{Status: out.Status, Records: append(out.Records,
			domain.DNSRecord{Type: "MX", Name: *f.MailFromDomain, Value: "feedback-smtp." + region + ".amazonses.com", Priority: ptr(int32(10)), Status: is},
			domain.DNSRecord{Type: "TXT", Name: *f.MailFromDomain, Value: "v=spf1 " + spfInclude + " ~all", Status: is})}
	}
	out.Records = append(out.Records, a.spf(ctx, name))
	return out
}

func status(s string) domain.VerificationStatus {
	switch s {
	case "SUCCESS":
		return domain.StatusVerified
	case "FAILED":
		return domain.StatusFailed
	case "NOT_STARTED":
		return domain.StatusUnverified
	}
	return domain.StatusPending
}

// spf is the SPF record of the domain itself. SES doesn't check it, and sends
// without it, so Uplink looks. A domain may have only one: SES is added to it.
func (a *Adapter) spf(ctx context.Context, name string) domain.DNSRecord {
	r := domain.DNSRecord{Type: "TXT", Name: name, Value: "v=spf1 " + spfInclude + " ~all", Status: domain.StatusUnverified}
	texts, err := a.lookupTXT(ctx, name)
	if err != nil {
		return r
	}
	for _, text := range texts {
		terms := strings.Fields(text)
		if len(terms) == 0 || !strings.EqualFold(terms[0], "v=spf1") {
			continue
		}
		for _, t := range terms[1:] {
			if strings.EqualFold(strings.TrimPrefix(t, "+"), spfInclude) {
				r.Value, r.Status = text, domain.StatusVerified
				return r
			}
		}
		r.Value = strings.Join(append([]string{"v=spf1", spfInclude}, terms[1:]...), " ")
		return r
	}
	return r
}
