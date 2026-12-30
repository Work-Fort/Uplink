// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	policyv1 "github.com/Work-Fort/Proto/gen/go/workfort/policy/v1"
	uplinkv1 "github.com/Work-Fort/Proto/gen/go/workfort/uplink/v1"

	"github.com/Work-Fort/Uplink/internal/infra/mailservertest"
	"github.com/Work-Fort/Uplink/internal/infra/resendtest"
)

func TestCLIAdminProvidersDomainsSendersSuppressions(t *testing.T) {
	each(t, func(d *daemon) {
		admin, nobody := d.person("admin"), d.person("nobody")

		// Providers.
		p := read[uplinkv1.ProviderConnection](admin, "providers", "create", "--name", "Main", "--kind", "resend", "--credential-ref", "mail-main", "--daily-cap", "50", "--monthly-cap", "900")
		if p.Name != "Main" || p.CredentialRef != "mail-main" || !p.GetEnabled() || p.GetFortDailyRecipientCap() != 50 || p.GetFortMonthlyRecipientCap() != 900 {
			d.Errorf("%v", p)
		}
		admin.has([]string{"Kind:", "amazon_ses", "Enabled:", "no"}, "providers", "create", "--name", "Second", "--kind", "amazon-ses", "--credential-ref", "mail-other", "--enabled=false")
		admin.fails("--kind must be one of resend, amazon_ses, cloudflare_email_worker, imap_smtp, mailgun", "providers", "create", "--name", "x", "--kind", "fax", "--credential-ref", "mail-main")
		admin.fails("--daily-cap must be", "providers", "create", "--name", "x", "--kind", "resend", "--credential-ref", "mail-main", "--daily-cap", "many")
		if _, errs, code := admin.run("", "providers", "create", "--name", "x", "--kind", "resend", "--credential-ref", "re_Synthetic_Secret123"); code != 1 || !strings.Contains(errs, "invalid_request") || strings.Contains(errs, "Synthetic") {
			d.Errorf("%d %s", code, errs)
		}
		p = read[uplinkv1.ProviderConnection](admin, "providers", "update", p.Id, "--name", "First", "--daily-cap", "60", "--monthly-cap", "none")
		if p.Name != "First" || p.CredentialRef != "mail-main" || !p.GetEnabled() || p.GetFortDailyRecipientCap() != 60 || p.FortMonthlyRecipientCap != nil {
			d.Errorf("%v", p)
		}
		admin.fails("nothing to change", "providers", "update", p.Id)
		admin.fails("revision_conflict, HTTP 409", "providers", "update", p.Id, "--name", "Late", "--revision", "1")
		admin.has([]string{"First", "resend", "mail-main"}, "providers", "get", p.Id)
		admin.has([]string{"First", "Second", "SECRET REFERENCE"}, "providers", "list")
		if l := read[uplinkv1.ListProviderConnectionsResponse](admin, "providers", "list", "--page-size", "1"); len(l.Connections) != 1 || l.NextPageToken == "" {
			d.Errorf("%v", l)
		}
		admin.has([]string{"Daily limit:", "60", "Used this month:", "ok"}, "providers", "quota", p.Id)
		if q := read[uplinkv1.ProviderQuotaStatus](admin, "providers", "quota", p.Id); q.ConnectionId != p.Id || q.GetFortDailyCap() != 60 {
			d.Errorf("%v", q)
		}
		nobody.fails("permission_denied, HTTP 403", "providers", "list")

		// Domains.
		name := "admin.example"
		provider.AddDomain(obj{"id": "dom-admin", "name": name, "status": "verified", "capabilities": obj{"sending": "enabled", "receiving": "disabled"},
			"records": []any{obj{"record": "SPF", "name": "send", "type": "TXT", "value": "synthetic", "status": "verified"},
				obj{"record": "DKIM", "name": "resend._domainkey", "type": "TXT", "value": "synthetic", "status": "verified"}}})
		dom := read[uplinkv1.Domain](admin, "domains", "create", "--domain", name)
		if dom.Domain != name || dom.OutboundConnectionId != "" {
			d.Errorf("%v", dom)
		}
		dom = read[uplinkv1.Domain](admin, "domains", "update", dom.Id, "--outbound", p.Id, "--inbound", p.Id)
		dom = read[uplinkv1.Domain](admin, "domains", "update", dom.Id, "--inbound", "")
		if dom.OutboundConnectionId != p.Id || dom.InboundConnectionId != "" {
			d.Errorf("%v", dom)
		}
		admin.fails("nothing to change", "domains", "update", dom.Id)
		admin.fails("--direction must be one of inbound, outbound", "domains", "verify", dom.Id, "--direction", "up")
		admin.fails("revision_conflict", "domains", "verify", dom.Id, "--direction", "outbound", "--revision", "1")
		dom = read[uplinkv1.Domain](admin, "domains", "verify", dom.Id, "--direction", "outbound")
		if dom.OutboundVerification.GetStatus() != uplinkv1.DomainVerificationStatus_DOMAIN_VERIFICATION_STATUS_VERIFIED {
			d.Errorf("%v", dom)
		}
		admin.has([]string{name, "Sending status:", "verified", "DNS RECORD FOR", "resend._domainkey"}, "domains", "get", dom.Id)
		admin.has([]string{name, "SENDING", "verified"}, "domains", "list")
		if l := read[uplinkv1.ListDomainsResponse](admin, "domains", "list"); len(l.Domains) != 1 {
			d.Errorf("%v", l)
		}

		// Senders.
		box := read[uplinkv1.Mailbox](admin, "mailboxes", "create", "--name", "Team", "--class", "human", "--allowed-domain", "example.org", "--allowed-recipient", "kim@example.net").Id
		if m := read[uplinkv1.Mailbox](admin, "mailboxes", "update", box, "--allowed-recipient", ""); len(m.OutboundLimits.GetAllowedRecipients()) != 0 || len(m.OutboundLimits.GetAllowedRecipientDomains()) != 1 {
			d.Errorf("%v", m)
		}
		s := read[uplinkv1.SenderIdentity](admin, "senders", "create", "--domain", dom.Id, "--mailbox", box, "--address", "team@"+name, "--display-name", "Team", "--reply-to", "answers@"+name)
		if !s.Verified || !s.GetEnabled() || s.DisplayName != "Team" || s.ReplyToAddress != "answers@"+name {
			d.Errorf("%v", s)
		}
		s = read[uplinkv1.SenderIdentity](admin, "senders", "update", s.Id, "--display-name", "Crew", "--reply-to", "")
		if !s.GetEnabled() || s.DisplayName != "Crew" || s.ReplyToAddress != "" {
			d.Errorf("%v", s)
		}
		admin.has([]string{"Crew", "Enabled:", "no"}, "senders", "update", s.Id, "--enabled=false")
		admin.fails("nothing to change", "senders", "update", s.Id)
		admin.fails(`no sender has the ID "snd_none"`, "senders", "update", "snd_none", "--display-name", "x")
		admin.has([]string{"team@" + name, "Crew"}, "senders", "list")
		if l := read[uplinkv1.ListSenderIdentitiesResponse](admin, "senders", "list", "--mailbox", box); len(l.SenderIdentities) > 1 {
			d.Errorf("%v", l)
		}

		// Suppressions.
		e := read[uplinkv1.SuppressionEntry](admin, "suppressions", "create", "--address", "kim@example.org")
		if e.Address != "kim@example.org" || e.ExpiresAt != nil || e.Reason != uplinkv1.SuppressionReason_SUPPRESSION_REASON_MANUAL {
			d.Errorf("%v", e)
		}
		until := time.Now().Add(48 * time.Hour).UTC().Truncate(time.Second).Format(time.RFC3339)
		admin.has([]string{"ada@example.org", until}, "suppressions", "create", "--address", "ada@example.org", "--expires-at", until)
		admin.fails("--expires-at must be a time", "suppressions", "create", "--address", "bo@example.org", "--expires-at", "tomorrow")
		admin.has([]string{"kim@example.org", "never", "ada@example.org", "manual"}, "suppressions", "list")
		if l := read[uplinkv1.ListSuppressionsResponse](admin, "suppressions", "list", "--address", "ada@example.org"); len(l.Suppressions) != 1 {
			d.Errorf("%v", l)
		}
		if out := admin.ok("suppressions", "delete", e.Id, "--json"); out != "{}\n" {
			d.Error(out)
		}
		admin.fails("not_found, HTTP 404", "suppressions", "delete", e.Id)

		// What others use can't go, and then all of it does.
		admin.fails("HTTP 409", "providers", "delete", p.Id)
		admin.fails("revision_conflict", "senders", "delete", s.Id, "--revision", "1")
		admin.has([]string{"Deleted."}, "senders", "delete", s.Id)
		admin.has([]string{"Deleted."}, "domains", "delete", dom.Id)
		admin.has([]string{"Deleted."}, "providers", "delete", p.Id)
		admin.fails("not_found, HTTP 404", "providers", "get", p.Id)
		admin.fails("not_found, HTTP 404", "domains", "get", dom.Id)
	})
}

func TestCLIQuarantineReprocessAndDiscard(t *testing.T) {
	each(t, func(d *daemon) {
		d.withFiles()
		id, secret := d.provider("mail-main"), resendtest.Secret(d.cfg.DB)
		must(d.T, os.WriteFile(filepath.Join(d.cfg.SecretsDir, "mail-main.webhook"), []byte(secret), 0o600))
		d.admin("201", "POST", "/v1/domains", obj{"domain": "example.com", "inbound_connection_id": id})
		d.allow("keeper", "", "uplink:quarantine:manage")
		keeper := d.person("keeper")
		keeper.has([]string{"No quarantined items."}, "quarantine", "list")
		for n := range 2 {
			message := fmt.Sprintf("cli-%d-%s", n, id)
			provider.Receive(message, []byte("From: kim@example.org\r\nTo: team@example.com\r\nSubject: Secret subject\r\n\r\nHello"), obj{"to": []string{"team@example.com"}})
			body := resendtest.Event("email.received", message, obj{"to": []string{"team@example.com"}})
			if got := d.webhook("/v1/webhooks/inbound/"+id, resendtest.Sign(secret, "msg_"+message, time.Now(), body), body); got != 200 {
				d.Fatal(got)
			}
		}
		list := func(args ...string) *uplinkv1.ListQuarantinedItemsResponse {
			d.Helper()
			return read[uplinkv1.ListQuarantinedItemsResponse](keeper, append([]string{"quarantine", "list"}, args...)...)
		}
		for deadline := time.Now().Add(15 * time.Second); len(list().Items) < 2; time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				d.Fatal("the mail doesn't arrive")
			}
		}
		items := list().Items
		first, second := items[0], items[1]
		if one := list("--page-size", "1"); len(one.Items) != 1 || one.NextPageToken == "" || list("--page-token", one.NextPageToken, "--page-size", "1").Items[0].Id != second.Id {
			d.Errorf("%v", one)
		}
		keeper.has([]string{first.Id, second.Id, "envelope_unproven", "CLAIMED RECIPIENTS"}, "quarantine", "list")
		if out := keeper.ok("quarantine", "list"); strings.Contains(out, "Secret") {
			d.Error(out)
		}

		// Nothing proves where it belongs, so it stays.
		same := []string{"quarantine", "reprocess", first.Id, "--revision", fmt.Sprint(first.Revision), "--idempotency-key", "synthetic"}
		for range 2 {
			if r := read[uplinkv1.ReprocessQuarantinedResponse](keeper, same...); r.QuarantineId != first.Id || r.Outcome != uplinkv1.ReprocessOutcome_REPROCESS_OUTCOME_STILL_UNROUTABLE {
				d.Errorf("%v", r)
			}
		}
		keeper.has([]string{"Outcome:", "still_unroutable"}, "quarantine", "reprocess", second.Id) // with its own key and revision
		keeper.fails("revision_conflict, HTTP 409", "quarantine", "reprocess", first.Id, "--revision", "99")
		keeper.fails(`no quarantined item has the ID "qrn_none"`, "quarantine", "reprocess", "qrn_none")

		keeper.fails("revision_conflict, HTTP 409", "quarantine", "discard", first.Id, "--revision", "99")
		keeper.has([]string{"Discarded."}, "quarantine", "discard", first.Id)
		if left := list().Items; len(left) != 1 || left[0].Id != second.Id {
			d.Errorf("%v", left)
		}
		if out := keeper.ok("quarantine", "discard", second.Id, "--json"); out != "{}\n" || len(list().Items) != 0 {
			d.Error(out)
		}
		d.person("nobody").fails("permission_denied, HTTP 403", "quarantine", "list")
	})
}

func TestCLIAgentSendingModes(t *testing.T) {
	each(t, func(d *daemon) {
		d.withFiles()
		_, sender := d.sendable()
		admin := d.person("admin")
		dom := read[uplinkv1.ListDomainsResponse](admin, "domains", "list").Domains[0].Id
		box := read[uplinkv1.Mailbox](admin, "mailboxes", "create", "--name", "Robot", "--class", "agent", "--assigned-agent", "agt_1").Id
		from := read[uplinkv1.SenderIdentity](admin, "senders", "create", "--domain", dom, "--mailbox", box, "--address", "robot@cli.example", "--reply-to", "people@cli.example").Id
		d.allow("owner", box, "uplink:mailbox:read", "uplink:mailbox:authorize_send")
		policy := d.admin("200", "GET", "/v1/policy/shared", nil)["snapshot"].(obj)["policy"].(obj)
		scope := obj{"mailbox": box}
		policy["rules"] = append(policy["rules"].([]any), obj{"principals": []string{"agent:agt_1"}, "grants": []obj{{"permission": "uplink:mailbox:read", "scope": scope},
			{"permission": "uplink:mailbox:draft", "scope": scope}, {"permission": "uplink:mailbox:send", "scope": scope}}})
		d.admin("200", "PUT", "/v1/policy/shared", obj{"draft": obj{"policy": policy}})
		agent := d.agent(box)
		owner := d.person("owner")
		owner.has([]string{"No agent sending rules yet."}, "sending", "list", box)
		create := func(args ...string) []string {
			return append([]string{"sending", "create", box, "--sender", from, "--agent", "agt_1"}, args...)
		}

		// Restricted: only some addresses, and only so many.
		owner.fails("limit-mode", create("--recipient-mode", "any")...) // both are the person's choice
		owner.fails("--recipient-mode must be one of any, allowlist", create("--recipient-mode", "some", "--limit-mode", "unlimited")...)
		owner.fails("invalid_request", create("--recipient-mode", "allowlist", "--limit-mode", "limited", "--daily-limit", "5")...)
		owner.fails("invalid_request", "sending", "create", box, "--sender", sender, "--agent", "agt_1", "--recipient-mode", "any", "--limit-mode", "unlimited", "--reply-to", "x@cli.example") // of another mailbox
		a := read[uplinkv1.AgentSendAuthorization](owner, create("--recipient-mode", "allowlist", "--recipient", "kim@example.org", "--recipient", "ada@example.org",
			"--limit-mode", "limited", "--hourly-limit", "2", "--daily-limit", "9", "--max-per-message", "1")...)
		if l := a.Limits; len(a.Recipients.AllowedAddresses) != 2 || l.GetHourlyRecipientLimit() != 2 || l.GetDailyRecipientLimit() != 9 || l.GetMaxRecipientsPerMessage() != 1 || a.ReplyToAddress != "people@cli.example" {
			d.Errorf("%v", a)
		}
		// What has no flag stays.
		a = read[uplinkv1.AgentSendAuthorization](owner, "sending", "update", box, a.Id, "--daily-limit", "none", "--hourly-limit", "3")
		if l := a.Limits; len(a.Recipients.AllowedAddresses) != 2 || l.GetHourlyRecipientLimit() != 3 || l.DailyRecipientLimit != nil || l.GetMaxRecipientsPerMessage() != 1 || a.ReplyToAddress != "people@cli.example" {
			d.Errorf("%v", a)
		}
		owner.fails("nothing to change", "sending", "update", box, a.Id)
		owner.fails("revision_conflict, HTTP 409", "sending", "update", box, a.Id, "--hourly-limit", "8", "--revision", "1")
		owner.has([]string{"allowlist", "kim@example.org, ada@example.org", "Hourly limit:", "3", "limited", "agt_1"}, "sending", "get", box, a.Id)

		// The agent sends under it, and only what it covers.
		draft := func(to string, more ...string) string {
			d.Helper()
			return read[uplinkv1.Draft](agent, append([]string{"drafts", "create", box, "--from", from, "--to", to, "--subject", "Report", "--body", "Done"}, more...)...).Id
		}
		agent.fails("HTTP 403", "drafts", "submit", box, draft("bo@example.org"), "--authorization", a.Id)
		ours := draft("kim@example.org")
		agent.fails("HTTP 409", "drafts", "submit", box, ours, "--authorization", a.Id, "--authorization-revision", "1")
		if s := read[uplinkv1.Submission](agent, "drafts", "submit", box, ours, "--authorization", a.Id); s.DraftId != ours || s.RecipientCount != 1 {
			d.Errorf("%v", s)
		}
		if u := read[uplinkv1.AgentSendAuthorizationUsage](owner, "sending", "usage", box, a.Id); u.AuthorizationId != a.Id || u.GetHourlyUsed() != 1 || u.GetDailyUsed() != 1 {
			d.Errorf("%v", u)
		}
		owner.has([]string{"Sent this hour:", "Sent today:"}, "sending", "usage", box, a.Id)

		// A person can open it all up, and later end it.
		a = read[uplinkv1.AgentSendAuthorization](owner, "sending", "update", box, a.Id, "--recipient-mode", "any", "--limit-mode", "unlimited")
		unrestricted := func(a *uplinkv1.AgentSendAuthorization) bool {
			l := a.Limits
			return a.State == uplinkv1.AgentSendAuthorizationState_AGENT_SEND_AUTHORIZATION_STATE_ACTIVE && a.Recipients.Mode == uplinkv1.AgentSendRecipientMode_AGENT_SEND_RECIPIENT_MODE_ANY &&
				len(a.Recipients.AllowedAddresses) == 0 && l.Mode == uplinkv1.AgentSendLimitMode_AGENT_SEND_LIMIT_MODE_UNLIMITED &&
				l.HourlyRecipientLimit == nil && l.DailyRecipientLimit == nil && l.MaxRecipientsPerMessage == nil
		}
		if !unrestricted(a) {
			d.Errorf("%v", a)
		}
		owner.fails("revision_conflict, HTTP 409", "sending", "revoke", box, a.Id, "--revision", "1")
		if a = read[uplinkv1.AgentSendAuthorization](owner, "sending", "revoke", box, a.Id); a.State != uplinkv1.AgentSendAuthorizationState_AGENT_SEND_AUTHORIZATION_STATE_REVOKED {
			d.Errorf("%v", a)
		}
		agent.fails("HTTP 4", "drafts", "submit", box, draft("kim@example.org"), "--authorization", a.Id)

		// Unrestricted from the start, for as long as nobody revokes it.
		b := read[uplinkv1.AgentSendAuthorization](owner, create("--recipient-mode", "any", "--limit-mode", "unlimited", "--reply-to", "robot@cli.example")...)
		if !unrestricted(b) || b.ReplyToAddress != "robot@cli.example" {
			d.Errorf("%v", b)
		}
		read[uplinkv1.Submission](agent, "drafts", "submit", box, draft("anybody@example.net", "--reply-to", "robot@cli.example"), "--authorization", b.Id)
		owner.has([]string{a.Id, "revoked", b.Id, "active", "unlimited"}, "sending", "list", box)
		if l := read[uplinkv1.ListAgentSendAuthorizationsResponse](owner, "sending", "list", box, "--state", "active"); len(l.Authorizations) != 1 || l.Authorizations[0].Id != b.Id {
			d.Errorf("%v", l)
		}
		// And back to a restricted one.
		b = read[uplinkv1.AgentSendAuthorization](owner, "sending", "update", box, b.Id, "--recipient-mode", "allowlist", "--recipient", "kim@example.org", "--limit-mode", "limited", "--daily-limit", "4")
		if len(b.Recipients.AllowedAddresses) != 1 || b.Limits.GetDailyRecipientLimit() != 4 {
			d.Errorf("%v", b)
		}
		owner.has([]string{"State:", "revoked", "Revoked by:"}, "sending", "revoke", box, b.Id)
		d.person("writer").fails("not_found, HTTP 404", "sending", "list", box)
	})
}

func TestCLIInboxImportConsentAndRevoke(t *testing.T) {
	each(t, func(d *daemon) {
		// This name never resolves, so nothing is read from anywhere.
		section := mailservertest.Section(993, "implicit")
		section["host"] = "imap.invalid"
		must(d.T, os.WriteFile(filepath.Join(d.cfg.SecretsDir, "imap-main"), []byte(mailservertest.Secret(obj{"imap": section})), 0o600))
		admin := d.person("admin")
		id := read[uplinkv1.ProviderConnection](admin, "providers", "create", "--name", "Old inbox", "--kind", "imap-smtp", "--credential-ref", "imap-main").Id
		box := read[uplinkv1.Mailbox](admin, "mailboxes", "create", "--name", "Team", "--class", "human").Id
		d.allow("reader", box, "uplink:mailbox:read")
		admin.has([]string{"No inbox import."}, "inbox-import", "get", id)
		admin.fails("has no inbox import", "inbox-import", "revoke", id)

		// A preview says who reads it and what comes, and starts nothing. The
		// directory of Hive arrives in the background.
		preview := []string{"inbox-import", "preview", id, "--mailbox", box, "--mode", "include_existing"}
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			if _, errs, code := admin.run("", preview...); code == 0 {
				break
			} else if time.Now().After(deadline) {
				d.Fatal(errs)
			}
		}
		seen := read[uplinkv1.PreviewInboxImportResponse](admin, preview...)
		if seen.MailboxId != box || seen.ConsentDigest == "" || seen.Source.GetHost() != "imap.invalid" || seen.ImportMode != uplinkv1.InboxImportMode_INBOX_IMPORT_MODE_INCLUDE_EXISTING {
			d.Errorf("%v", seen)
		}
		admin.has([]string{"All mail in this inbox goes to the selected mailbox.", "user:reader", "Team", "imap.invalid:993", "Preview token:", seen.ConsentDigest}, preview...)
		admin.has([]string{"new_only"}, "inbox-import", "preview", id, "--mailbox", box)
		admin.fails("--mode must be one of new_only, include_existing", "inbox-import", "preview", id, "--mailbox", box, "--mode", "all")

		set := []string{"inbox-import", "set", id, "--mailbox", box, "--mode", "include-existing"}
		none := func() {
			d.Helper()
			if b := read[uplinkv1.GetInboxImportResponse](admin, "inbox-import", "get", id).Binding; b != nil {
				d.Fatalf("it started: %v", b)
			}
		}
		// Nothing starts for a preview that isn't so any more.
		d.allow("newcomer", box, "uplink:mailbox:read")
		admin.fails("consent_conflict, HTTP 409", append(set, "--preview-token", seen.ConsentDigest)...)
		none()

		seen = read[uplinkv1.PreviewInboxImportResponse](admin, preview...)
		b := read[uplinkv1.InboxImportBinding](admin, append(set, "--confirm-scope", "--preview-token", seen.ConsentDigest)...)
		if b.MailboxId != box || b.State != uplinkv1.InboxImportState_INBOX_IMPORT_STATE_ACTIVE || b.ConsentDigest != seen.ConsentDigest || b.AuthorizedBy.GetSubject() != "admin" {
			d.Errorf("%v", b)
		}
		admin.has([]string{"active", "Team", "include_existing", "user:admin"}, "inbox-import", "get", id)
		admin.has([]string{"Importing into:"}, "inbox-import", "preview", id, "--mailbox", box, "--mode", "new-only")

		// It is replaced without one, and scripts may still say that they agree.
		again := read[uplinkv1.InboxImportBinding](admin, append(set, "--confirm-scope")...)
		if again.Id == b.Id && again.Revision == b.Revision {
			d.Errorf("%v", again)
		}
		admin.fails("revision_conflict, HTTP 409", "inbox-import", "revoke", id, "--revision", "99")
		admin.has([]string{"revoked", "user_revoked", "user:admin"}, "inbox-import", "revoke", id)
		if b := read[uplinkv1.GetInboxImportResponse](admin, "inbox-import", "get", id).Binding; b.GetState() != uplinkv1.InboxImportState_INBOX_IMPORT_STATE_REVOKED {
			d.Errorf("%v", b)
		}
		d.person("nobody").fails("permission_denied, HTTP 403", append(set, "--confirm-scope")...)
	})
}

func TestInboxImportDirectStartWithoutPreviewCeremony(t *testing.T) {
	each(t, func(d *daemon) {
		section := mailservertest.Section(993, "implicit")
		section["host"] = "imap.invalid"
		must(d.T, os.WriteFile(filepath.Join(d.cfg.SecretsDir, "imap-main"), []byte(mailservertest.Secret(obj{"imap": section})), 0o600))
		admin := d.person("admin")
		id := read[uplinkv1.ProviderConnection](admin, "providers", "create", "--name", "Old inbox", "--kind", "imap-smtp", "--credential-ref", "imap-main").Id
		box := read[uplinkv1.Mailbox](admin, "mailboxes", "create", "--name", "Team", "--class", "human").Id
		set := []string{"inbox-import", "set", id, "--mailbox", box, "--mode", "include_existing"}
		// The directory of Hive arrives in the background.
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			_, errs, code := admin.run("", set...)
			if code == 0 {
				break
			}
			if !strings.Contains(errs, "HTTP 503") || time.Now().After(deadline) {
				d.Fatal(errs)
			}
		}
		b := read[uplinkv1.GetInboxImportResponse](admin, "inbox-import", "get", id).Binding
		if b.GetState() != uplinkv1.InboxImportState_INBOX_IMPORT_STATE_ACTIVE || b.GetMailboxId() != box {
			d.Errorf("%v", b)
		}
		admin.fails("consent_conflict, HTTP 409", append(set, "--preview-token", strings.Repeat("0", 64))...)
		admin.has([]string{"active", "Team"}, append(set, "--confirm-scope")...) // as scripts say it
	})
}

func TestCLIPolicyCommands(t *testing.T) {
	each(t, func(d *daemon) {
		admin, nobody := d.person("admin"), d.person("nobody")
		admin.has([]string{"uplink:mailbox:read", "mailbox", "PERMISSION"}, "policy", "capabilities")
		if l := read[policyv1.ListCapabilitiesResponse](admin, "policy", "capabilities"); l.Service != "uplink" || len(l.Capabilities) == 0 {
			d.Errorf("%v", l)
		}
		first := read[policyv1.GetPolicyResponse](admin, "policy", "get").Snapshot
		admin.has([]string{"Revision:", "user:admin"}, "policy", "get")

		dir := d.TempDir()
		write := func(name, text string) string {
			d.Helper()
			must(d.T, os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600))
			return filepath.Join(dir, name)
		}
		text := admin.ok("policy", "get", "--hujson")
		end := strings.LastIndex(text, "}")
		same, broken := write("same", text), write("broken", text[:end])
		wrong := write("wrong", strings.ReplaceAll(text, "uplink:policy:read", "uplink:policy:sing"))
		admin.has([]string{"The policy is valid."}, "policy", "validate", "--file", same)
		if r := read[policyv1.ValidatePolicyResponse](admin, "policy", "validate", "--file", same); !r.Report.Valid {
			d.Errorf("%v", r)
		}
		for _, file := range []string{broken, wrong} {
			out, errs, code := admin.run("", "policy", "validate", "--file", file)
			if code != 1 || !strings.Contains(out, "error") || !strings.Contains(errs, "the policy is not valid") {
				d.Errorf("%d %q %q", code, out, errs)
			}
			admin.fails("the policy is not valid, so it was not saved; error", "policy", "set", "--file", file)
		}

		// A new revision, from the standard input.
		out, errs, code := admin.run("// Synthetic comment\n"+text, "policy", "set", "--file", "-", "--note", "Say why", "--base-revision", fmt.Sprint(first.Revision.Revision), "--json")
		if code != 0 || !strings.Contains(out, `"saved":true`) {
			d.Fatalf("%d %s %s", code, out, errs)
		}
		admin.fails("revision_conflict, HTTP 409", "policy", "set", "--file", same, "--base-revision", fmt.Sprint(first.Revision.Revision))
		admin.has([]string{"Say why", "Synthetic comment"}, "policy", "get")
		l := read[policyv1.ListPolicyRevisionsResponse](admin, "policy", "revisions")
		if len(l.Revisions) < 2 || l.Revisions[0].Note != "Say why" {
			d.Fatalf("%v", l)
		}
		admin.has([]string{"REVISION", "Say why", "More: add --before "}, "policy", "revisions", "--limit", "1")
		if old := read[policyv1.GetPolicyRevisionResponse](admin, "policy", "revision", fmt.Sprint(first.Revision.Revision)); old.Snapshot.Hujson != first.Hujson {
			d.Errorf("%v", old)
		}
		admin.fails("must be a number", "policy", "revision", "latest")
		admin.has([]string{"Rolled back from:"}, "policy", "rollback", "--revision", fmt.Sprint(first.Revision.Revision), "--note", "Undo")
		if out := admin.ok("policy", "get", "--hujson"); out != text {
			d.Errorf("%s, want %s", out, text)
		}

		// Who may do what.
		admin.has([]string{"user:admin", "yes"}, "policy", "eval", "--principal", "user:admin", "--permission", "uplink:policy:admin")
		if e := read[policyv1.EvalPolicyResponse](admin, "policy", "eval", "--principal", "user:nobody", "--permission", "uplink:policy:admin"); len(e.Decisions) != 1 || e.Decisions[0].Allowed {
			d.Errorf("%v", e)
		}
		admin.has([]string{"For mailbox mbx_none:", "no"}, "policy", "eval", "--principal", "user:nobody", "--permission", "uplink:mailbox:read", "--mailbox", "mbx_none", "--file", same)
		admin.fails("principal permission", "policy", "eval")

		for _, args := range [][]string{{"capabilities"}, {"get"}, {"set", "--file", same}, {"validate", "--file", same}, {"revisions"}, {"revision", "1"}, {"rollback", "--revision", "1"},
			{"eval", "--principal", "user:admin"}} {
			nobody.fails("permission_denied, HTTP 403", append([]string{"policy"}, args...)...)
		}
	})
}
