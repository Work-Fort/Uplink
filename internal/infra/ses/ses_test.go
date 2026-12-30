// SPDX-License-Identifier: Apache-2.0

package ses_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Uplink/internal/domain"
	"github.com/Work-Fort/Uplink/internal/infra/mailmime"
	"github.com/Work-Fort/Uplink/internal/infra/ses"
	"github.com/Work-Fort/Uplink/internal/infra/sestest"
)

type object = map[string]any

func account(more map[string]string) domain.Account {
	return domain.Account{ConnectionID: "con_1", Credential: domain.NewSecret(sestest.Credential(more))}
}

func same(t *testing.T, what string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s:\n got %+v\nwant %+v", what, got, want)
	}
}

// ---- Sending

func outgoing(to ...domain.Recipient) domain.OutgoingMessage {
	return domain.OutgoingMessage{IdempotencyKey: "sub_1", Recipients: to, Content: domain.MessageContent{
		From: domain.EmailAddress{Address: "team@example.com", DisplayName: "Das Team, größer"}, Subject: "Hi", BodyText: "Hello",
		To: []domain.EmailAddress{{Address: "kim@example.org", DisplayName: "Kim"}}}}
}

var (
	kim    = domain.Recipient{Address: "kim@example.org", Header: domain.HeaderTo}
	lee    = domain.Recipient{Address: "lee@example.org", Header: domain.HeaderCc}
	hidden = domain.Recipient{Address: "hidden@example.org", Header: domain.HeaderBcc}
)

func TestSubmit(t *testing.T) {
	aws := sestest.New()
	m := outgoing(kim, lee, hidden)
	m.InReplyTo = "<m1@example.org>"
	m.Content.ReplyTo = []domain.EmailAddress{{Address: "desk@example.com"}}
	m.Content.Subject = "Pläne " + strings.Repeat("für später ", 40)
	m.Content.BodyText = "Grüße\n" + strings.Repeat("long ", 500) + "\n.\nend"
	data := strings.Repeat("synthetic ", 50)
	m.Content.Attachments = []domain.StoredObject{{Filename: "plän.txt", MediaType: "text/plain", SizeBytes: int64(len(data))}, {Filename: "m.eml", MediaType: "message/rfc822", SizeBytes: int64(len(data))}}
	m.Open = func(context.Context, domain.StoredObject) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader(data)), nil
	}
	r, err := ses.New(ses.Config{Transport: aws}).Submit(t.Context(), account(map[string]string{"configuration_set": "uplink-events"}), m)
	if err != nil || r.ProviderMessageID != "0102-msg-1" {
		t.Fatalf("%+v, %v", r, err)
	}
	s := aws.Sent()[0]
	same(t, "the envelope", [][]string{s.To, s.Cc, s.Bcc}, [][]string{{kim.Address}, {lee.Address}, {hidden.Address}})
	same(t, "the tags", s.Tags, map[string]string{"uplink_submission": "sub_1"})
	if s.Set != "uplink-events" || strings.Contains(string(s.Raw), "hidden") {
		t.Errorf("%q\n%s", s.Set, s.Raw)
	}
	for l := range strings.SplitSeq(string(s.Raw), "\r\n") {
		if len(l) > 300 || strings.ContainsAny(l, "\r\n") {
			t.Errorf("a bad line: %q", l)
		}
	}
	var got domain.InboundMessage
	if err := mailmime.Parse(s.Raw, &got); err != nil {
		t.Fatal(err)
	}
	c := got.Content
	same(t, "the sender", c.From, m.Content.From)
	same(t, "To", c.To, m.Content.To)
	same(t, "Cc", c.Cc, []domain.EmailAddress{{Address: lee.Address}})
	same(t, "Reply-To", c.ReplyTo, m.Content.ReplyTo)
	if c.Subject != m.Content.Subject || strings.ReplaceAll(c.BodyText, "\r\n", "\n") != m.Content.BodyText || got.ThreadID != m.InReplyTo {
		t.Errorf("%q\n%q\n%q", c.Subject, c.BodyText, got.ThreadID)
	}
	same(t, "the files", got.Files, []domain.InboundFile{{Filename: "plän.txt", MediaType: "text/plain", Data: []byte(data)}, {Filename: "m.eml", MediaType: "application/octet-stream", Data: []byte(data)}})
}

func TestSubmitToHiddenRecipientsOnly(t *testing.T) {
	aws := sestest.New()
	if _, err := ses.New(ses.Config{Transport: aws}).Submit(t.Context(), account(nil), outgoing(hidden)); err != nil {
		t.Fatal(err)
	}
	if raw := string(aws.Sent()[0].Raw); !strings.Contains(raw, "\r\nTo: undisclosed-recipients:;\r\n") || strings.Contains(raw, "hidden@") {
		t.Error(raw)
	}
}

func TestSubmitWithARole(t *testing.T) {
	aws := sestest.New()
	a := ses.New(ses.Config{Transport: aws})
	with := account(map[string]string{"role_arn": "arn:aws:iam::111122223333:role/uplink", "external_id": "fort"})
	for range 2 {
		if _, err := a.Submit(t.Context(), with, outgoing(kim)); err != nil {
			t.Fatal(err)
		}
	}
	same(t, "the calls", aws.Calls(), []string{"POST sts.eu-west-1.amazonaws.com/", "POST email.eu-west-1.amazonaws.com/v2/email/outbound-emails", "POST email.eu-west-1.amazonaws.com/v2/email/outbound-emails"})
	if !strings.Contains(aws.LastAuthorization(), "Credential=role-id/") {
		t.Error("it isn't signed with the keys of the role")
	}
	// The same connection with another credential must not go on with the old role.
	if _, err := a.Submit(t.Context(), account(nil), outgoing(kim)); err != nil || !strings.Contains(aws.LastAuthorization(), "Credential=synthetic-id/") {
		t.Errorf("%v", err)
	}
}

func outcome(err error, now time.Time) string {
	var throttled *domain.ThrottledError
	switch {
	case err == nil:
		return "sent"
	case errors.Is(err, domain.ErrRejected):
		return "rejected"
	case errors.As(err, &throttled):
		return fmt.Sprintf("wait %s %v", throttled.Until.Sub(now), throttled.Quota)
	}
	return "unknown"
}

func TestSubmitFailures(t *testing.T) {
	now := time.Now()
	const text = "kim@example.org isn't fine"
	late := sestest.Error(429, "TooManyRequestsException", "Maximum sending rate exceeded.")
	late.Header.Set("Retry-After", "7")
	for name, c := range map[string]struct {
		res  *http.Response
		err  error
		want string
	}{
		"rate":           {sestest.Error(429, "TooManyRequestsException", "Maximum sending rate exceeded."), nil, "wait 1s false"},
		"retry after":    {late, nil, "wait 7s false"},
		"throttling 400": {sestest.Error(400, "ThrottlingException", "Rate exceeded"), nil, "wait 1s false"},
		"daily quota":    {sestest.Error(429, "TooManyRequestsException", "Daily message quota exceeded."), nil, "wait 1h0m0s true"},
		"limit":          {sestest.Error(400, "LimitExceededException", text), nil, "wait 1h0m0s true"},
		"paused":         {sestest.Error(400, "SendingPausedException", text), nil, "wait 1h0m0s false"},
		"refused":        {sestest.Error(400, "MessageRejected", text), nil, "rejected"},
		"wrong keys":     {sestest.Error(403, "InvalidClientTokenId", text), nil, "rejected"},
		"broken":         {sestest.Error(500, "InternalServiceErrorException", text), nil, "unknown"},
		"unavailable":    {sestest.Error(503, "ServiceUnavailable", text), nil, "unknown"},
		"timeout":        {sestest.Error(408, "RequestTimeout", text), nil, "unknown"},
		"cut off":        {nil, io.ErrUnexpectedEOF, "unknown"},
		"no ID":          {sestest.Answer(200, "", "{}"), nil, "unknown"},
	} {
		aws := sestest.New()
		aws.Refuse(func(*http.Request) (*http.Response, error) { return c.res, c.err })
		_, err := ses.New(ses.Config{Transport: aws, Now: func() time.Time { return now }}).Submit(t.Context(), account(nil), outgoing(kim))
		if got := outcome(err, now); got != c.want || strings.Contains(err.Error(), "example.org") || strings.Contains(err.Error(), "synthetic") {
			t.Errorf("%s: %s (%v), want %s", name, got, err, c.want)
		}
		if len(aws.Calls()) != 1 {
			t.Errorf("%s: it was called %d times", name, len(aws.Calls()))
		}
	}

	aws := sestest.New()
	a := ses.New(ses.Config{Transport: aws, Now: func() time.Time { return now }})
	many := make([]domain.Recipient, 51)
	for i := range many {
		many[i] = domain.Recipient{Address: fmt.Sprintf("r%d@example.org", i), Header: domain.HeaderBcc}
	}
	large := outgoing(kim)
	large.Content.Attachments = []domain.StoredObject{{SizeBytes: 29 << 20}}
	for name, c := range map[string]struct {
		by domain.Account
		m  domain.OutgoingMessage
	}{
		"not JSON":        {domain.Account{Credential: domain.NewSecret("synthetic")}, outgoing(kim)},
		"another host":    {account(map[string]string{"region": "attacker.example/"}), outgoing(kim)},
		"unknown setting": {account(map[string]string{"regoin": "x"}), outgoing(kim)},
		"no keys":         {account(map[string]string{"access_key_id": ""}), outgoing(kim)},
		"many recipients": {account(nil), outgoing(many...)},
		"no recipients":   {account(nil), outgoing()},
		"large files":     {account(nil), large},
	} {
		if _, err := a.Submit(t.Context(), c.by, c.m); !errors.Is(err, domain.ErrRejected) || strings.Contains(err.Error(), "synthetic") {
			t.Errorf("%s: %v", name, err)
		}
	}
	same(t, "the calls", len(aws.Calls()), 0)
	// What never left can go later.
	aws.Unreachable(true)
	if _, err := a.Submit(t.Context(), account(nil), outgoing(kim)); outcome(err, now) != "wait 1m0s false" {
		t.Errorf("without a connection: %v", err)
	}
}

// ---- Domains

func TestDomains(t *testing.T) {
	aws := sestest.New()
	txt := map[string][]string{"ready.example": {"other", "v=spf1 include:amazonses.com -all"}, "shared.example": {"v=spf1 include:_spf.example.net ~all"}}
	a := ses.New(ses.Config{Transport: aws, LookupTXT: func(_ context.Context, name string) ([]string, error) { return txt[name], nil }})
	dkim := object{"Status": "SUCCESS", "SigningAttributesOrigin": "AWS_SES", "Tokens": []string{"k1"}}
	aws.SetIdentity("ready.example", object{"IdentityType": "DOMAIN", "VerifiedForSendingStatus": true, "VerificationStatus": "SUCCESS", "DkimAttributes": dkim})
	aws.SetIdentity("shared.example", object{"IdentityType": "DOMAIN", "VerifiedForSendingStatus": true, "DkimAttributes": object{"Status": "SUCCESS", "SigningHostedZone": "k.dkim.example.net", "Tokens": []string{"k1"}}})
	aws.SetIdentity("from.example", object{"IdentityType": "DOMAIN", "VerifiedForSendingStatus": true, "MailFromAttributes": object{"MailFromDomain": "bounce.from.example", "MailFromDomainStatus": "PENDING", "BehaviorOnMxFailure": "USE_DEFAULT_VALUE"}})
	aws.SetIdentity("bad.example", object{"IdentityType": "DOMAIN", "VerificationStatus": "FAILED", "DkimAttributes": object{"Status": "FAILED", "Tokens": []string{"k1"}}})
	for name, c := range map[string]struct {
		want    domain.VerificationStatus
		records []string
	}{
		"ready.example":  {domain.StatusVerified, []string{"CNAME k1._domainkey.ready.example k1.dkim.amazonses.com VERIFIED", "TXT ready.example v=spf1 include:amazonses.com -all VERIFIED"}},
		"shared.example": {domain.StatusVerified, []string{"CNAME k1._domainkey.shared.example k1.k.dkim.example.net VERIFIED", "TXT shared.example v=spf1 include:amazonses.com include:_spf.example.net ~all UNVERIFIED"}},
		"from.example": {domain.StatusVerified, []string{"MX bounce.from.example feedback-smtp.eu-west-1.amazonses.com PENDING",
			"TXT bounce.from.example v=spf1 include:amazonses.com ~all PENDING"}},
		"bad.example": {domain.StatusFailed, []string{"CNAME k1._domainkey.bad.example k1.dkim.amazonses.com FAILED", "TXT bad.example v=spf1 include:amazonses.com ~all UNVERIFIED"}},
		"new.example": {domain.StatusPending, []string{"CNAME one._domainkey.new.example one.dkim.amazonses.com PENDING", "CNAME two._domainkey.new.example two.dkim.amazonses.com PENDING",
			"CNAME three._domainkey.new.example three.dkim.amazonses.com PENDING", "TXT new.example v=spf1 include:amazonses.com ~all UNVERIFIED"}},
	} {
		got, err := a.VerifyDomain(t.Context(), account(nil), name, domain.Outbound)
		var records []string
		for _, r := range got.Records {
			records = append(records, fmt.Sprintf("%s %s %s %s", r.Type, r.Name, r.Value, r.Status))
		}
		if err != nil || got.Status != c.want {
			t.Errorf("%s: %s, %v", name, got.Status, err)
		}
		same(t, name, records, c.records)
	}
	if _, err := a.VerifyDomain(t.Context(), account(nil), "ready.example", domain.Inbound); !errors.Is(err, domain.ErrUnsupported) {
		t.Errorf("inbound: %v", err)
	}
	aws.Refuse(func(*http.Request) (*http.Response, error) {
		return sestest.Error(500, "InternalFailure", "ready.example"), nil
	})
	if _, err := a.VerifyDomain(t.Context(), account(nil), "ready.example", domain.Outbound); err == nil || strings.Contains(err.Error(), "ready.example") {
		t.Errorf("%v", err)
	}
}

// ---- Events

func with(m sestest.Message, field, value string) sestest.Message {
	m[field] = value
	return m
}

func TestSignatures(t *testing.T) {
	now := time.Now()
	secret := account(nil).Credential
	note := func() sestest.Message { return sestest.Notification("m-1", now, "text") }
	for name, c := range map[string]struct {
		m sestest.Message
		// after changes what was signed.
		after [2]string
		ok    bool
	}{
		"right":                  {m: note(), ok: true},
		"with a subject":         {m: with(note(), "Subject", "Amazon SES"), ok: true},
		"with an empty subject":  {m: with(note(), "Subject", ""), ok: true},
		"version 1":              {m: with(note(), "SignatureVersion", "1"), ok: true},
		"tried again for long":   {m: sestest.Notification("m-1", now.Add(-time.Hour), "text"), ok: true},
		"stale":                  {m: sestest.Notification("m-1", now.Add(-2*time.Hour), "text")},
		"from the future":        {m: sestest.Notification("m-1", now.Add(time.Hour), "text")},
		"another topic":          {m: with(note(), "TopicArn", "arn:aws:sns:eu-west-1:999999999999:uplink")},
		"unknown version":        {m: with(note(), "SignatureVersion", "3")},
		"unknown type":           {m: with(note(), "Type", "Other")},
		"other text":             {m: note(), after: [2]string{"text", "texT"}},
		"another ID":             {m: note(), after: [2]string{"m-1", "m-2"}},
		"http":                   {m: with(note(), "SigningCertURL", strings.Replace(sestest.CertURL, "https", "http", 1))},
		"another host":           {m: with(note(), "SigningCertURL", "https://attacker.example/SimpleNotificationService-0a1b.pem")},
		"a host that ends so":    {m: with(note(), "SigningCertURL", "https://sns.eu-west-1.amazonaws.com.attacker.example/SimpleNotificationService-0a1b.pem")},
		"a user in front":        {m: with(note(), "SigningCertURL", "https://sns.eu-west-1.amazonaws.com@attacker.example/SimpleNotificationService-0a1b.pem")},
		"a port":                 {m: with(note(), "SigningCertURL", "https://sns.eu-west-1.amazonaws.com:8443/SimpleNotificationService-0a1b.pem")},
		"a bucket":               {m: with(note(), "SigningCertURL", "https://s3.eu-west-1.amazonaws.com/SimpleNotificationService-0a1b.pem")},
		"another region":         {m: with(note(), "SigningCertURL", strings.Replace(sestest.CertURL, "eu-west-1", "us-east-1", 1))},
		"another path":           {m: with(note(), "SigningCertURL", "https://sns.eu-west-1.amazonaws.com/?Action=x&y=SimpleNotificationService-0a1b.pem")},
		"a path with more in it": {m: with(note(), "SigningCertURL", "https://sns.eu-west-1.amazonaws.com/x/../SimpleNotificationService-0a1b.pem")},
		"no such certificate":    {m: with(note(), "SigningCertURL", "https://sns.eu-west-1.amazonaws.com/SimpleNotificationService-ffff.pem")},
	} {
		aws := sestest.New()
		body := aws.Sign(c.m)
		if c.after[0] != "" {
			body = []byte(strings.Replace(string(body), c.after[0], c.after[1], 1))
		}
		e, err := ses.New(ses.Config{Transport: aws}).ReadWebhook(t.Context(), secret, domain.Webhook{Body: body, Now: now})
		if c.ok != (err == nil) || !c.ok && !errors.Is(err, domain.ErrUnauthenticated) || c.ok && e.ID != "m-1" {
			t.Errorf("%s: %+v, %v", name, e, err)
		}
		for _, call := range aws.Calls() {
			if !strings.HasPrefix(call, "GET sns.eu-west-1.amazonaws.com/SimpleNotificationService-") {
				t.Errorf("%s: it called %s", name, call)
			}
		}
	}

	aws := sestest.New()
	a := ses.New(ses.Config{Transport: aws})
	// Another key than the one that the certificate is for.
	if _, err := a.ReadWebhook(t.Context(), secret, domain.Webhook{Body: sestest.New().Sign(note()), Now: now}); !errors.Is(err, domain.ErrUnauthenticated) {
		t.Errorf("another key: %v", err)
	}
	for range 3 {
		if _, err := a.ReadWebhook(t.Context(), secret, domain.Webhook{Body: aws.Sign(note()), Now: now}); err != nil {
			t.Error(err)
		}
	}
	same(t, "certificates fetched", len(aws.Calls()), 1)
	if _, err := a.ReadWebhook(t.Context(), account(map[string]string{"sns_topic_arn": ""}).Credential, domain.Webhook{Body: aws.Sign(note()), Now: now}); err == nil {
		t.Error("a connection without a topic takes events")
	}
	aws.Unreachable(true)
	if _, err := ses.New(ses.Config{Transport: aws}).ReadWebhook(t.Context(), secret, domain.Webhook{Body: aws.Sign(note()), Now: now}); !errors.Is(err, domain.ErrUnavailable) {
		t.Errorf("without the certificate: %v", err)
	}
}

func TestSubscription(t *testing.T) {
	aws, now := sestest.New(), time.Now()
	a := ses.New(ses.Config{Transport: aws})
	m := sestest.Notification("m-1", now, "You have chosen to subscribe")
	m["Type"], m["Token"], m["SubscribeURL"] = "SubscriptionConfirmation", "abc123", "https://attacker.example/confirm"
	e, err := a.ReadWebhook(t.Context(), account(nil).Credential, domain.Webhook{Body: aws.Sign(m), Now: now})
	if err != nil || e.Kind != domain.WebhookConfirm {
		t.Fatalf("%+v, %v", e, err)
	}
	if err := a.ConfirmWebhook(t.Context(), account(nil), e.Payload); err != nil {
		t.Error(err)
	}
	same(t, "the calls", aws.Calls(), []string{"GET sns.eu-west-1.amazonaws.com/SimpleNotificationService-0a1b.pem", "GET sns.eu-west-1.amazonaws.com/"})
	// The connection has another topic by now.
	other := account(map[string]string{"sns_topic_arn": sestest.Topic + "2"})
	if err := a.ConfirmWebhook(t.Context(), other, e.Payload); err != nil || len(aws.Calls()) != 2 {
		t.Errorf("%v, %v", err, aws.Calls())
	}
	m["Type"] = "UnsubscribeConfirmation"
	if e, err := a.ReadWebhook(t.Context(), account(nil).Credential, domain.Webhook{Body: aws.Sign(m), Now: now}); err != nil || e.Kind != domain.WebhookOther {
		t.Errorf("%+v, %v", e, err)
	}
}

func TestEvents(t *testing.T) {
	aws, now := sestest.New(), time.Now()
	a := ses.New(ses.Config{Transport: aws})
	const sent, at = "2026-03-02T10:00:00.000Z", "2026-03-02T10:00:05.000Z"
	when := time.Date(2026, 3, 2, 10, 0, 5, 0, time.UTC)
	mail := object{"timestamp": sent, "messageId": "0102-msg-1", "destination": []string{"kim@example.org", "lee@example.org"}, "tags": object{"uplink_submission": []string{"sub_1"}}}
	who := func(list ...string) (out []object) {
		for _, one := range list {
			out = append(out, object{"emailAddress": one})
		}
		return out
	}
	event := func(state domain.RecipientState, why domain.SuppressionReason, to ...string) []domain.DeliveryEvent {
		return []domain.DeliveryEvent{{ProviderMessageID: "0102-msg-1", IdempotencyKey: "sub_1", AcceptedAt: when.Add(-5 * time.Second), Recipients: to, State: state, Suppress: why, OccurredAt: when}}
	}
	untagged := event(domain.RecipientBounced, domain.SuppressedHardBounce, "kim@example.org")
	untagged[0].IdempotencyKey, untagged[0].AcceptedAt = "", time.Time{}
	rejected := event(domain.RecipientFailed, "", "kim@example.org", "lee@example.org")
	rejected[0].OccurredAt = when.Add(-5 * time.Second)
	for name, c := range map[string]struct {
		event any
		want  []domain.DeliveryEvent
	}{
		"delivery":     {object{"eventType": "Delivery", "mail": mail, "delivery": object{"timestamp": at, "recipients": []string{"kim@example.org"}}}, event(domain.RecipientDelivered, "", "kim@example.org")},
		"delay":        {object{"eventType": "DeliveryDelay", "mail": mail, "deliveryDelay": object{"timestamp": at, "delayedRecipients": who("kim@example.org")}}, event(domain.RecipientDeferred, "", "kim@example.org")},
		"hard bounce":  {object{"eventType": "Bounce", "mail": mail, "bounce": object{"timestamp": at, "bounceType": "Permanent", "bouncedRecipients": who("Kim <kim@example.org>")}}, event(domain.RecipientBounced, domain.SuppressedHardBounce, "kim@example.org")},
		"soft bounce":  {object{"eventType": "Bounce", "mail": mail, "bounce": object{"timestamp": at, "bounceType": "Transient", "bouncedRecipients": who("kim@example.org")}}, event(domain.RecipientBounced, "", "kim@example.org")},
		"complaint":    {object{"eventType": "Complaint", "mail": mail, "complaint": object{"timestamp": at, "complaintFeedbackType": "abuse", "complainedRecipients": who("kim@example.org", "lee@example.org")}}, event(domain.RecipientComplained, domain.SuppressedComplaint, "kim@example.org", "lee@example.org")},
		"notification": {object{"notificationType": "Bounce", "mail": object{"timestamp": sent, "messageId": "0102-msg-1"}, "bounce": object{"timestamp": at, "bounceType": "Permanent", "bouncedRecipients": who("kim@example.org")}}, untagged},
		"rejected":     {object{"eventType": "Reject", "mail": mail, "reject": object{"reason": "Bad content"}}, rejected},
		"not spam":     {object{"eventType": "Complaint", "mail": mail, "complaint": object{"timestamp": at, "complaintFeedbackType": "not-spam", "complainedRecipients": who("kim@example.org")}}, nil},
		"opened":       {object{"eventType": "Open", "mail": mail}, nil},
		"a greeting":   {"Successfully validated SNS topic for Amazon SES event publishing.", nil},
	} {
		e, err := a.ReadWebhook(t.Context(), account(nil).Credential, domain.Webhook{Body: aws.Sign(sestest.Notification("m-1", now, c.event)), Now: now})
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if c.want == nil {
			if e.Kind != domain.WebhookOther {
				t.Errorf("%s: %+v", name, e)
			}
			continue
		}
		got, err := a.DeliveryEvents(e.Payload)
		if err != nil || e.Kind != domain.WebhookDelivery {
			t.Errorf("%s: %s, %v", name, e.Kind, err)
		}
		same(t, name, got, c.want)
	}
}
