// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	uplinkv1 "github.com/Work-Fort/Proto/gen/go/workfort/uplink/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Uplink/internal/config"
	"github.com/Work-Fort/Uplink/internal/infra/cfworkertest"
)

// person uses the commands as a user.
type person struct {
	*testing.T
	token string
	flags []string
}

func (d *daemon) person(sub string) *person {
	d.Helper()
	token := d.token(sub)
	file := filepath.Join(d.TempDir(), "token")
	must(d.T, os.WriteFile(file, []byte(token+"\n"), 0o600))
	return &person{d.T, token, []string{"--url", "http://" + d.cfg.Addr, "--token-file", file}}
}

func (p *person) run(stdin string, args ...string) (out, errs string, code int) {
	p.Helper()
	ctx, cancel := context.WithTimeout(p.Context(), time.Minute)
	defer cancel()
	var o, e bytes.Buffer
	code = run(ctx, append(args, p.flags...), strings.NewReader(stdin), &o, &e)
	if p.token != "" && strings.Contains(o.String()+e.String(), p.token) {
		p.Errorf("%v shows the token", args)
	}
	return o.String(), e.String(), code
}

// ok runs a command that must work, and returns what it prints.
func (p *person) ok(args ...string) string {
	p.Helper()
	out, errs, code := p.run("", args...)
	if code != 0 || errs != "" {
		p.Fatalf("%v: %d %s", args, code, errs)
	}
	return out
}

// has checks what a command prints for people.
func (p *person) has(want []string, args ...string) {
	p.Helper()
	out := p.ok(args...)
	for _, w := range want {
		if !strings.Contains(out, w) {
			p.Errorf("%v lacks %q:\n%s", args, w, out)
		}
	}
}

// fails runs a command that must not work.
func (p *person) fails(want string, args ...string) {
	p.Helper()
	out, errs, code := p.run("", args...)
	if code != 1 || !strings.HasPrefix(errs, "uplink: ") || !strings.Contains(errs, want) || out != "" {
		p.Errorf("%v: %d, %q, %q, want %q", args, code, out, errs, want)
	}
}

// read runs a command with --json, whose answer must be the message M.
func read[M any, P interface {
	*M
	proto.Message
}](p *person, args ...string) P {
	p.Helper()
	m := P(new(M))
	raw := p.ok(append(args, "--json")...)
	must(p.T, wire.Unmarshal([]byte(raw), m))
	again, err := wire.Marshal(m)
	must(p.T, err)
	if string(again)+"\n" != raw {
		p.Errorf("%v: %s is not ProtoJSON of %T", args, raw, m)
	}
	return m
}

const inbound = "From: Kim <kim@example.org>\r\nTo: team@example.com\r\nSubject: Harvest \x1b[31mplans\r\nMIME-Version: 1.0\r\n" +
	"Content-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\nContent-Type: text/plain\r\n\r\nBring the \x1b]0;owned\x07cart\r\n" +
	"--b\r\nContent-Type: text/plain\r\nContent-Disposition: attachment; filename=list.txt\r\n\r\nsynthetic list\r\n--b--\r\n"

func TestCLIMailboxesAndDeliveries(t *testing.T) {
	each(t, func(d *daemon) {
		s3 := d.withFiles()
		secret := cfworkertest.Secret(d.cfg.DB)
		must(d.T, os.WriteFile(filepath.Join(d.cfg.SecretsDir, "cf-main"), []byte(secret), 0o600))
		in := d.admin("201", "POST", "/v1/providers", obj{"name": "In", "adapter_kind": "PROVIDER_ADAPTER_KIND_CLOUDFLARE_EMAIL_WORKER", "credential_ref": "cf-main", "enabled": true})["id"].(string)
		dom := d.admin("201", "POST", "/v1/domains", obj{"domain": "example.com", "inbound_connection_id": in})
		admin := d.person("admin")
		m := read[uplinkv1.Mailbox](admin, "mailboxes", "create", "--name", "Team", "--class", "human", "--address", "team@example.com", "--address", "crew@example.com",
			"--sensitive", "--daily-limit", "50", "--hourly-limit", "10", "--max-recipients", "5")
		if m.Name != "Team" || len(m.Addresses) != 2 || !m.Sensitive || m.OutboundLimits.GetDailyRecipientCap() != 50 || m.OutboundLimits.GetMaxRecipientsPerMessage() != 5 {
			d.Errorf("%v", m)
		}
		admin.has([]string{"Name:", "Robot", "agent", "agt_1"}, "mailboxes", "create", "--name", "Robot", "--class", "agent", "--assigned-agent", "agt_1")
		admin.fails("--class must be one of human, agent", "mailboxes", "create", "--name", "x", "--class", "robot")
		admin.fails(`"class"`, "mailboxes", "create", "--name", "x")

		// An update leaves alone what it doesn't name, also the other limits.
		m = read[uplinkv1.Mailbox](admin, "mailboxes", "update", m.Id, "--name", "Crew", "--daily-limit", "60", "--hourly-limit", "none")
		if l := m.OutboundLimits; m.Name != "Crew" || len(m.Addresses) != 2 || !m.Sensitive || l.GetDailyRecipientCap() != 60 || l.HourlyRecipientCap != nil || l.GetMaxRecipientsPerMessage() != 5 {
			d.Errorf("%v", m)
		}
		admin.fails("revision_conflict, HTTP 409", "mailboxes", "update", m.Id, "--name", "Late", "--revision", "1")
		admin.fails("nothing to change", "mailboxes", "update", m.Id)
		admin.fails("--daily-limit must be", "mailboxes", "update", m.Id, "--daily-limit", "-1")
		admin.has([]string{"Crew", "60", "none"}, "mailboxes", "get", m.Id)
		admin.has([]string{"Daily limit:", "60", "ok"}, "mailboxes", "quota", m.Id)
		if q := read[uplinkv1.MailboxQuotaStatus](admin, "mailboxes", "quota", m.Id); q.MailboxId != m.Id || q.GetDailyCap() != 60 {
			d.Errorf("%v", q)
		}
		admin.has([]string{"ID", "NAME", "Crew", "team@example.com"}, "mailboxes", "list")
		page := read[uplinkv1.ListMailboxesResponse](admin, "mailboxes", "list", "--page-size", "1")
		if len(page.Mailboxes) != 1 || page.NextPageToken == "" {
			d.Fatalf("%v", page)
		}
		admin.has([]string{"More: add --page-token "}, "mailboxes", "list", "--page-size", "1")
		if rest := read[uplinkv1.ListMailboxesResponse](admin, "mailboxes", "list", "--page-token", page.NextPageToken, "--page-size", "1"); len(rest.Mailboxes) != 1 || rest.Mailboxes[0].Id == page.Mailboxes[0].Id {
			d.Errorf("%v", rest)
		}

		// Real mail comes in.
		send := func(id string, raw string) {
			if got := d.webhook("/v1/webhooks/inbound/"+in, cfworkertest.Sign(secret, id, time.Now(), "kim@example.org", "team@example.com", []byte(raw)), []byte(raw)); got != 200 {
				d.Fatal(got)
			}
		}
		send("event-0000000000000001", inbound) // which proves that the domain receives
		// Once the domain is verified, this one would be delivered too.
		d.allow("keeper", "", "uplink:quarantine:manage")
		for deadline := time.Now().Add(15 * time.Second); len(d.as("keeper", "200", "GET", "/v1/quarantine", nil)) == 0; time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				d.Fatal("the mail isn't quarantined")
			}
		}
		dom = d.admin("200", "GET", "/v1/domains/"+dom["id"].(string), nil)
		d.admin("200", "POST", "/v1/domains/"+dom["id"].(string)+"/verify", obj{"direction": "MAIL_DIRECTION_INBOUND", "expected_revision": dom["revision"]})
		send("event-0000000000000002", inbound)
		send("event-0000000000000003", "From: ada@example.org\r\nTo: team@example.com\r\nSubject: Lunch\r\n\r\nAt noon")
		d.allow("reader", m.Id, "uplink:mailbox:read", "uplink:mailbox:read_sensitive")
		reader := d.person("reader")
		list := func(args ...string) []*uplinkv1.DeliverySummary {
			d.Helper()
			return read[uplinkv1.ListDeliveriesResponse](reader, append([]string{"mail", "list", m.Id}, args...)...).Deliveries
		}
		for deadline := time.Now().Add(15 * time.Second); len(list()) < 2; time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				d.Fatal("the mail doesn't arrive")
			}
		}
		found := list("--folder", "inbox", "--query", "harvest")
		if len(found) != 1 || len(list("--folder", "archive")) != 0 || len(list("--page-size", "1")) != 1 {
			d.Fatalf("%v", found)
		}
		id := found[0].Id
		out := reader.ok("mail", "list", m.Id)
		if !strings.Contains(out, "Kim <kim@example.org>") || !strings.Contains(out, "files:1") || !strings.Contains(out, "Lunch") || strings.ContainsAny(out, "\x1b\x07") {
			d.Errorf("%q", out)
		}
		if out = reader.ok("mail", "get", m.Id, id); !strings.Contains(out, "Bring the") || !strings.Contains(out, "list.txt") || strings.ContainsAny(out, "\x1b\x07") {
			d.Errorf("%q", out)
		}
		reader.fails("--folder must be one of inbox, sent, archive, trash", "mail", "list", m.Id, "--folder", "spam")

		if got := read[uplinkv1.Delivery](reader, "mail", "update", m.Id, id, "--read", "--star", "--folder", "archive"); !got.GetIsRead() || !got.GetIsStarred() || got.Folder != uplinkv1.DeliveryFolder_DELIVERY_FOLDER_ARCHIVE {
			d.Errorf("%v", got)
		}
		if got := read[uplinkv1.Delivery](reader, "mail", "update", m.Id, id, "--unread"); got.GetIsRead() || !got.GetIsStarred() || got.Folder != uplinkv1.DeliveryFolder_DELIVERY_FOLDER_ARCHIVE {
			d.Errorf("%v", got)
		}
		reader.has([]string{"trash", "Starred:    no"}, "mail", "update", m.Id, id, "--unstar", "--folder", "trash")
		if len(list("--folder", "trash")) != 1 || len(list()) != 1 {
			d.Error("the message is not in the trash")
		}
		reader.fails("nothing to change", "mail", "update", m.Id, id)
		reader.fails("read unread", "mail", "update", m.Id, id, "--read", "--unread")

		reader.flags = append(reader.flags, "--storage-ca-cert", s3.CACertFile)
		file := read[uplinkv1.Delivery](reader, "mail", "get", m.Id, id).Attachments[0]
		to := filepath.Join(d.TempDir(), "list.txt")
		reader.has([]string{"Saved"}, "mail", "download", m.Id, id, file.Id, "--out", to)
		if got, err := os.ReadFile(to); err != nil || !strings.HasPrefix(string(got), "synthetic list") {
			d.Errorf("%q, %v", got, err)
		}
		if got := reader.ok("mail", "download", m.Id, id, file.Id, "--link-only"); !strings.HasPrefix(got, s3.URL+"/") {
			d.Error(got)
		}
		reader.fails("out link-only", "mail", "download", m.Id, id, file.Id)
	})
}

func (d *daemon) sendable() (id, sender string) {
	d.Helper()
	record := func(kind, name string) obj {
		return obj{"record": kind, "name": name, "type": "TXT", "value": "synthetic", "status": "verified"}
	}
	provider.AddDomain(obj{"id": "dom-cli", "name": "cli.example", "status": "verified", "capabilities": obj{"sending": "enabled", "receiving": "disabled"},
		"records": []any{record("SPF", "send"), record("DKIM", "resend._domainkey")}})
	dom := d.admin("201", "POST", "/v1/domains", obj{"domain": "cli.example", "outbound_connection_id": d.provider("mail-main")})
	dom = d.admin("200", "POST", "/v1/domains/"+dom["id"].(string)+"/verify", obj{"direction": "MAIL_DIRECTION_OUTBOUND", "expected_revision": dom["revision"]})
	if got := dom["outbound_verification"].(obj)["status"]; got != "DOMAIN_VERIFICATION_STATUS_VERIFIED" {
		d.Fatal(got)
	}
	id = d.admin("201", "POST", "/v1/mailboxes", obj{"name": "Team", "mailbox_class": "MAILBOX_CLASS_HUMAN", "addresses": []string{"team@cli.example"}})["id"].(string)
	sender = d.admin("201", "POST", "/v1/sender-identities", obj{"domain_id": dom["id"], "address": "team@cli.example", "reply_to_address": "answers@cli.example", "mailbox_id": id, "enabled": true})["id"].(string)
	d.allow("writer", id, "uplink:mailbox:read", "uplink:mailbox:draft", "uplink:mailbox:send")
	return id, sender
}

func TestCLIDraftLifecycleAndDirectAttachments(t *testing.T) {
	each(t, func(d *daemon) {
		s3 := d.withFiles()
		box, sender := d.sendable()
		writer := d.person("writer")
		writer.flags = append(writer.flags, "--storage-ca-cert", s3.CACertFile)

		out, errs, code := writer.run("Hello\nfrom the standard input\n", "drafts", "create", box, "--from", sender, "--to", "Kim <kim@example.org>, ada@example.org", "--to", "bo@example.org",
			"--cc", "cy@example.org", "--subject", "Plans", "--body-file", "-", "--json")
		if code != 0 {
			d.Fatal(errs)
		}
		var draft uplinkv1.Draft
		must(d.T, wire.Unmarshal([]byte(out), &draft))
		if len(draft.To) != 3 || draft.To[0].DisplayName != "Kim" || draft.BodyText != "Hello\nfrom the standard input\n" {
			d.Errorf("%v", &draft)
		}
		id := draft.Id
		// What has no flag stays, but the Reply-To of the sender is not made the draft's own.
		title := "New plans " + box
		got := read[uplinkv1.Draft](writer, "drafts", "update", box, id, "--subject", title, "--cc", "")
		if got.Subject != title || len(got.To) != 3 || len(got.Cc) != 0 || got.BodyText != draft.BodyText || got.Revision != 2 {
			d.Errorf("%v", got)
		}
		domains := d.admin("200", "GET", "/v1/domains", nil)["domains"].([]any)
		other := d.admin("201", "POST", "/v1/sender-identities", obj{"domain_id": domains[0].(obj)["id"], "address": "other@cli.example", "mailbox_id": box, "enabled": true})["id"].(string)
		if got = read[uplinkv1.Draft](writer, "drafts", "update", box, id, "--from", other); len(got.ReplyTo) != 0 || got.From.Address != "other@cli.example" {
			d.Errorf("the draft kept the Reply-To of its old sender: %v", got)
		}
		writer.fails("revision_conflict, HTTP 409", "drafts", "update", box, id, "--revision", "1", "--subject", "Late")
		writer.fails("nothing to change", "drafts", "update", box, id)
		writer.fails(`--to: "nobody" is not an address`, "drafts", "update", box, id, "--to", "nobody")
		writer.has([]string{"New plans", "editing", "from the standard input"}, "drafts", "get", box, id)
		writer.has([]string{"New plans", id}, "drafts", "list", box, "--status", "editing")
		if l := read[uplinkv1.ListDraftsResponse](writer, "drafts", "list", box, "--status", "pending_review"); len(l.Drafts) != 0 {
			d.Errorf("%v", l)
		}

		const data = "synthetic file"
		file, blob := filepath.Join(d.TempDir(), "a.txt"), filepath.Join(d.TempDir(), "blob.synthetic")
		must(d.T, os.WriteFile(file, []byte(data), 0o600))
		must(d.T, os.WriteFile(blob, []byte{0}, 0o600))
		got = read[uplinkv1.Draft](writer, "drafts", "attach", box, id, file)
		sum := sha256.Sum256([]byte(data))
		if len(got.Attachments) != 1 || got.Attachments[0].Sha256 != hex.EncodeToString(sum[:]) || got.Attachments[0].Filename != "a.txt" || got.Attachments[0].MediaType != "text/plain" || got.Attachments[0].SizeBytes != int64(len(data)) {
			d.Fatalf("%v", got.Attachments)
		}
		attachment := got.Attachments[0].Id
		saved := filepath.Join(d.TempDir(), "saved")
		if ref := read[uplinkv1.AttachmentRef](writer, "drafts", "download", box, id, attachment, "--out", saved); ref.Sha256 != hex.EncodeToString(sum[:]) {
			d.Errorf("%v", ref)
		}
		if raw, err := os.ReadFile(saved); err != nil || string(raw) != data {
			d.Errorf("%q, %v", raw, err)
		}
		if raw := writer.ok("drafts", "download", box, id, attachment, "--out", "-"); raw != data {
			d.Errorf("%q", raw)
		}
		direct := s3.Direct()
		if len(direct) != 3 || direct[0].Method != "PUT" || direct[1].Method != "GET" {
			d.Errorf("%v", direct)
		}
		for _, r := range direct {
			if _, there := r.Header["Authorization"]; there || strings.Contains(strings.Join(headerValues(r.Header), " "), writer.token) {
				d.Errorf("storage got the sign-in: %s", r.Method)
			}
		}
		link := read[uplinkv1.AttachmentDownloadLink](writer, "drafts", "download", box, id, attachment, "--link-only")
		if !strings.HasPrefix(link.Url, s3.URL) || len(s3.Direct()) != 3 {
			d.Errorf("%v", link)
		}
		writer.has([]string{"a.txt", "blob.synthetic", "application/octet-stream", "1 B"}, "drafts", "attach", box, id, blob)
		if got = read[uplinkv1.Draft](writer, "drafts", "detach", box, id, attachment); len(got.Attachments) != 1 {
			d.Errorf("%v", got)
		}

		if got = read[uplinkv1.Draft](writer, "drafts", "request-review", box, id); got.Status != uplinkv1.DraftStatus_DRAFT_STATUS_PENDING_REVIEW {
			d.Errorf("%v", got)
		}
		writer.fails("snapshot_conflict, HTTP 409", "drafts", "submit", box, id, "--snapshot-hash", strings.Repeat("0", 64))
		same := []string{"drafts", "submit", box, id, "--idempotency-key", "synthetic-key", "--revision", "7", "--snapshot-hash", got.SnapshotHash}
		if got.Revision != 7 {
			d.Fatal(got.Revision)
		}
		sent := read[uplinkv1.Submission](writer, same...)
		if again := read[uplinkv1.Submission](writer, same...); sent.DraftId != id || sent.RecipientCount != 3 || again.Id != sent.Id {
			d.Errorf("%v, then %v", sent, again)
		}

		out = writer.ok("drafts", "create", box, "--from", sender, "--body", "Not needed", "--json")
		must(d.T, wire.Unmarshal([]byte(out), &draft))
		if draft.Id == id {
			d.Fatal("the same draft")
		}
		writer.fails("revision_conflict", "drafts", "delete", box, draft.Id, "--revision", "9")
		writer.has([]string{"Deleted " + draft.Id}, "drafts", "delete", box, draft.Id)
		writer.fails("not_found, HTTP 404", "drafts", "get", box, draft.Id)
	})
}

func headerValues(h http.Header) (out []string) {
	for _, v := range h {
		out = append(out, v...)
	}
	return out
}

// noticed is a writer that says when it got something.
type noticed struct {
	io.Writer
	got chan struct{}
}

func (s noticed) Write(b []byte) (int, error) {
	n, err := s.Writer.Write(b)
	s.got <- struct{}{}
	return n, err
}

func TestCLISubmissionsEventsAndStorage(t *testing.T) {
	each(t, func(d *daemon) {
		d.withFiles()
		box, sender := d.sendable()
		writer := d.person("writer")
		if out := (&person{T: d.T, flags: writer.flags[:2]}).ok("health"); out != "Uplink is healthy.\n" { // without a sign-in
			d.Error(out)
		}
		if out := writer.ok("health", "--json"); out != "{}\n" {
			d.Error(out)
		}
		draft := read[uplinkv1.Draft](writer, "drafts", "create", box, "--from", sender, "--to", "kim@example.org", "--subject", "Plans", "--body", "Hello")
		first := read[uplinkv1.ListMailboxEventsResponse](writer, "events", "list", "--mailbox", box, "--limit", "1")
		if len(first.Events) != 1 {
			d.Fatalf("%v", first)
		}
		writer.has([]string{"draft_created", draft.Id, "Later events: add --after "}, "events", "list", "--mailbox", box)
		all := read[uplinkv1.ListMailboxEventsResponse](writer, "events", "list", "--mailbox", box)
		cursor := all.NextCursor
		writer.fails(`"mailbox"`, "events", "list")

		sent := read[uplinkv1.Submission](writer, "drafts", "submit", box, draft.Id)
		// What happened after the cursor comes at once, and then the command ends.
		if e := read[uplinkv1.MailboxEvent](writer, "events", "watch", "--mailbox", box, "--after", cursor, "--once", "--timeout", "20s"); e.MailboxId != box || e.EventId == cursor {
			d.Errorf("%v", e)
		}
		writer.has([]string{"cursor "}, "events", "watch", "--mailbox", box, "--after", cursor, "--timeout", "2s")

		for deadline := time.Now().Add(15 * time.Second); sent.State != uplinkv1.SubmissionState_SUBMISSION_STATE_ACCEPTED; time.Sleep(20 * time.Millisecond) {
			if sent = read[uplinkv1.Submission](writer, "submissions", "get", box, sent.Id); time.Now().After(deadline) {
				d.Fatalf("%v", sent)
			}
		}
		writer.has([]string{"accepted", "kim@example.org"}, "submissions", "get", box, sent.Id)
		writer.has([]string{sent.Id, "accepted"}, "submissions", "list", box, "--state", "accepted")
		if l := read[uplinkv1.ListSubmissionsResponse](writer, "submissions", "list", box, "--state", "failed-permanent", "--page-size", "5"); len(l.Submissions) != 0 {
			d.Errorf("%v", l)
		}
		writer.fails("--state must be one of queued,", "submissions", "list", box, "--state", "lost")

		// Without --after it begins now. Ending it, as with Ctrl-C, is no failure.
		writer.fails("no event within 300ms", "events", "watch", "--mailbox", box, "--once", "--timeout", "300ms")
		end := read[uplinkv1.ListMailboxEventsResponse](writer, "events", "list", "--mailbox", box, "--after", cursor).NextCursor
		ctx, stop := context.WithTimeout(d.Context(), 20*time.Second)
		defer stop()
		var lines, errs bytes.Buffer
		got, ended := make(chan struct{}, 9), make(chan int, 1)
		go func() {
			ended <- run(ctx, append([]string{"events", "watch", "--json", "--mailbox", box, "--after", end}, writer.flags...), nil, noticed{&lines, got}, &errs)
		}()
		live := read[uplinkv1.Draft](writer, "drafts", "create", box, "--from", sender)
		select {
		case <-got:
		case <-ctx.Done():
			d.Error("no event")
		}
		stop()
		if code := <-ended; code != 0 || !strings.Contains(lines.String(), live.Id) || strings.Count(lines.String(), "\n") != 1 {
			d.Errorf("%d %s%s", code, &lines, &errs)
		}
		d.person("nobody").fails("not_found, HTTP 404", "events", "watch", "--mailbox", box, "--once", "--timeout", "20s")

		writer.has([]string{"As of:", "mailbox", box, "Team"}, "storage", "usage")
		var usage obj
		must(d.T, json.Unmarshal([]byte(writer.ok("storage", "usage", "--json")), &usage))
		if usage["service"] != "uplink" || len(usage["buckets"].([]any)) != 1 {
			d.Errorf("%v", usage)
		}
	})
}

func TestHumanDraftSendsDirectlyWithoutConfirmCeremony(t *testing.T) {
	each(t, func(d *daemon) {
		d.withFiles()
		box, sender := d.sendable()
		admin := d.person("admin")
		dom := read[uplinkv1.ListDomainsResponse](admin, "domains", "list").Domains[0].Id
		robots := read[uplinkv1.Mailbox](admin, "mailboxes", "create", "--name", "Robot", "--class", "agent", "--assigned-agent", "agt_1").Id
		robot := read[uplinkv1.SenderIdentity](admin, "senders", "create", "--domain", dom, "--mailbox", robots, "--address", "robot@cli.example").Id
		d.allow("writer", robots, "uplink:mailbox:read", "uplink:mailbox:draft", "uplink:mailbox:send")
		d.allow("approver", robots, "uplink:mailbox:read", "uplink:mailbox:send", "uplink:mailbox:approve_send")
		policy := d.admin("200", "GET", "/v1/policy/shared", nil)["snapshot"].(obj)["policy"].(obj)
		scope := obj{"mailbox": robots}
		policy["rules"] = append(policy["rules"].([]any), obj{"principals": []string{"agent:agt_1"}, "grants": []obj{{"permission": "uplink:mailbox:read", "scope": scope},
			{"permission": "uplink:mailbox:draft", "scope": scope}}})
		d.admin("200", "PUT", "/v1/policy/shared", obj{"draft": obj{"policy": policy}})
		writer, approver, agent := d.person("writer"), d.person("approver"), d.agent(robots)
		draft := func(by *person, box, sender string) string {
			d.Helper()
			return read[uplinkv1.Draft](by, "drafts", "create", box, "--from", sender, "--to", "kim@example.org", "--subject", "Plans", "--body", "Hello").Id
		}

		// A person's draft goes out with one command, and scripts may still confirm it.
		for _, more := range [][]string{nil, {"--confirm"}} {
			id := draft(writer, box, sender)
			if s := read[uplinkv1.Submission](writer, append([]string{"drafts", "submit", box, id}, more...)...); s.DraftId != id || s.RecipientCount != 1 {
				d.Errorf("%v", s)
			}
		}

		// An agent's needs its review first, and then somebody who may approve it.
		id := draft(agent, robots, robot)
		approver.fails("state_conflict, HTTP 409", "drafts", "submit", robots, id, "--confirm")
		read[uplinkv1.Draft](agent, "drafts", "request-review", robots, id)
		agent.fails("permission_denied, HTTP 403", "drafts", "submit", robots, id)
		writer.fails("permission_denied, HTTP 403", "drafts", "submit", robots, id)
		if s := read[uplinkv1.Submission](approver, "drafts", "submit", robots, id); s.DraftId != id || s.ApprovedBy.GetSubject() != "approver" {
			d.Errorf("%v", s)
		}
	})
}

func TestCLIPermissionAndErrorHandling(t *testing.T) {
	each(t, func(d *daemon) {
		box, _, sender := d.writable()
		id := strings.TrimPrefix(box, "/v1/mailboxes/")
		writer, nobody := d.person("writer"), d.person("nobody")
		draft := read[uplinkv1.Draft](writer, "drafts", "create", id, "--from", sender)
		nobody.fails("permission_denied, HTTP 403", "mailboxes", "create", "--name", "Mine", "--class", "human")
		nobody.fails("not_found, HTTP 404", "mail", "list", id)
		nobody.fails("not_found, HTTP 404", "drafts", "get", id, draft.Id, "--json")
		writer.fails("revision_conflict, HTTP 409", "drafts", "update", id, draft.Id, "--subject", "x", "--revision", "5")
		writer.fails("state_conflict, HTTP 409", "drafts", "submit", id, draft.Id) // its domain isn't verified
		writer.fails("invalid_request, HTTP 400", "drafts", "create", id, "--from", "")
		writer.fails("is not an ID", "mail", "get", id, "..")
		writer.fails("unknown command", "mail", "burn")
		(&person{T: d.T, flags: []string{"--url", "http://" + d.cfg.Addr}}).fails("unauthenticated, HTTP 401", "mailboxes", "list")

		// Something before Uplink that quotes the request, and storage that isn't safe.
		link := `{"url":"http://storage.example/file"}`
		proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/download-link"):
				_, _ = io.WriteString(w, link)
			case strings.HasSuffix(r.URL.Path, "/submit"):
				w.WriteHeader(502)
			case strings.HasSuffix(r.URL.Path, "/health"):
				http.Redirect(w, r, "https://elsewhere.example/", http.StatusFound)
			default:
				w.WriteHeader(400)
				_ = json.NewEncoder(w).Encode(obj{"code": "bad", "detail": "\x1b[2Jcan't use " + r.Header.Get("Authorization")})
			}
		}))
		defer proxy.Close()
		writer.flags[1] = proxy.URL
		writer.fails("can't use Bearer [hidden] (bad, HTTP 400)", "mailboxes", "list")
		if _, errs, _ := writer.run("", "mailboxes", "list"); strings.Contains(errs, "\x1b") {
			d.Errorf("%q", errs)
		}
		writer.fails("Found (HTTP 302)", "health")
		writer.fails("must be https://", "mail", "download", "a", "b", "c", "--out", filepath.Join(d.TempDir(), "x"))
		link = `{"url":"https://user:synthetic@storage.example/file"}`
		writer.fails("must be https://", "drafts", "download", "a", "b", "c", "--link-only")
		// Who can't know if it was sent learns how to ask again.
		writer.fails("--revision 3 --snapshot-hash abc --idempotency-key again", "drafts", "submit", "a", "b", "--revision", "3", "--snapshot-hash", "abc", "--idempotency-key", "again")
		proxy.Close()
		writer.fails("Uplink doesn't answer", "health")
	})
}

// A file that isn't the one of the link doesn't replace anything.
func TestCLIRefusesOtherBytes(t *testing.T) {
	store := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "forged") }))
	defer store.Close()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(obj{"url": store.URL + "/file", "size_bytes": "6", "sha256": strings.Repeat("0", 64)})
	}))
	defer api.Close()
	dir := t.TempDir()
	ca, out := filepath.Join(t.TempDir(), "ca.pem"), filepath.Join(dir, "file")
	must(t, os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: store.Certificate().Raw}), 0o600))
	must(t, os.WriteFile(out, []byte("mine"), 0o600))
	p := &person{T: t, flags: []string{"--url", api.URL, "--storage-ca-cert", ca}}
	p.fails("not the one that Uplink knows", "mail", "download", "a", "b", "c", "--out", out)
	if raw, err := os.ReadFile(out); err != nil || string(raw) != "mine" {
		t.Errorf("%q, %v", raw, err)
	}
	if left, err := os.ReadDir(dir); err != nil || len(left) != 1 {
		t.Errorf("%v, %v", left, err)
	}
	p.flags = p.flags[:2]
	p.fails("the download failed", "mail", "download", "a", "b", "c", "--out", out) // by an authority that nobody trusts
}

func TestCLIConnectionSettings(t *testing.T) {
	var auth string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer api.Close()
	dir := t.TempDir()
	write := func(name, content string) string {
		must(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600))
		return filepath.Join(dir, name)
	}
	p := &person{T: t}
	want := func(token string, args ...string) {
		t.Helper()
		if p.ok(append([]string{"health"}, args...)...); auth != token {
			t.Errorf("%v: %q, want %q", args, auth, token)
		}
	}
	host, port, _ := strings.Cut(strings.TrimPrefix(api.URL, "http://"), ":")
	want("", "--host", host, "--port", port)
	t.Setenv("UPLINK_BIND", host)
	t.Setenv("UPLINK_PORT", port)
	want("")
	t.Setenv("UPLINK_PORT", "1")
	t.Setenv("UPLINK_URL", api.URL+"/")
	want("", "--port", "2")
	t.Setenv("UPLINK_CREDENTIALS_FILE", write("json", `{"token":"from-json"}`))
	want("Bearer from-json")
	want("Bearer plain", "--credentials-file", write("plain", "plain\n"))
	t.Setenv("UPLINK_TOKEN_FILE", write("token", "from-token\n"))
	want("Bearer from-token")
	want("Bearer from-json", "--credentials-file", filepath.Join(dir, "json"))

	p.fails("is not valid JSON", "health", "--token-file", write("broken", `{"token": sfk_synthetic`))
	p.fails("has something else than one token", "health", "--token-file", write("two", "synthetic one"))
	p.fails("has no token", "health", "--token-file", write("none", `{}`))
	p.fails("without a user", "health", "--url", "https://me:synthetic@example.com")
	p.fails("needs its key", "health", "--client-cert", "x")

	// Plain HTTP works everywhere, with a warning where others could listen. This
	// name never resolves.
	_, errs, code := p.run("", "health", "--url", "http://uplink.invalid")
	if code != 1 || !strings.Contains(errs, "Warning: this connection is plain HTTP") {
		t.Error(errs)
	}
}

func TestCLIClientCertificate(t *testing.T) {
	each(t, func(d *daemon) {
		mine := d.admin("201", "POST", "/v1/mailboxes", obj{"name": "Mine", "mailbox_class": "MAILBOX_CLASS_AGENT", "assigned_agent_id": "agt_1"})["id"].(string)
		policy := d.admin("200", "GET", "/v1/policy/shared", nil)["snapshot"].(obj)["policy"].(obj)
		policy["rules"] = append(policy["rules"].([]any), obj{"principals": []string{"agent:agt_1"}, "grants": []obj{{"permission": "uplink:mailbox:read", "scope": obj{"mailbox": mine}}}})
		d.admin("200", "PUT", "/v1/policy/shared", obj{"draft": obj{"policy": policy}})
		agent := d.agent(mine)
		agent.fails("no event within 300ms", "events", "watch", "--mailbox", mine, "--once", "--timeout", "300ms")
	})
}

// agent restarts the daemon with a listener for agents, and returns the agent
// "agt_1" once it can read its mailbox.
func (d *daemon) agent(mine string) *person {
	d.Helper()
	d.stop()
	dir, ca := d.TempDir(), newAuthority(d.T)
	caFile := filepath.Join(dir, "ca.crt")
	must(d.T, os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.cert.Raw}), 0o600))
	cert, key := ca.issue(d.T, dir, "uplink.example", x509.ExtKeyUsageServerAuth)
	d.cfg.MTLS = config.MTLS{Addr: freeAddr(d.T), CertFile: cert, KeyFile: key, ClientCAFile: caFile, SANSuffix: "agents.example"}
	d.start()
	cert, key = ca.issue(d.T, dir, "agt_1.agents.example", x509.ExtKeyUsageClientAuth)
	host, port, _ := strings.Cut(d.cfg.MTLS.Addr, ":")
	agent := &person{T: d.T, flags: []string{"--host", host, "--port", port, "--ca-cert", caFile, "--client-cert", cert, "--client-key", key}}
	// The directory of Hive arrives in the background.
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, errs, code := agent.run("", "mailboxes", "get", mine); code == 0 {
			break
		} else if time.Now().After(deadline) {
			d.Fatal(errs)
		}
	}
	return agent
}

func TestCLIDraftHTMLFlags(t *testing.T) {
	each(t, func(d *daemon) {
		box, sender := d.sendable()
		writer := d.person("writer")
		const html, other = `<p>Hello <b>Kim</b></p>`, `<p>See <a href="https://example.org/">this</a></p>`
		made := read[uplinkv1.Draft](writer, "drafts", "create", box, "--from", sender, "--html", `<p onclick="x()">Hello <b>Kim</b><script>x()</script></p>`)
		if made.GetBodyHtml() != html || made.BodyText != "Hello Kim" {
			d.Errorf("%v", made)
		}
		update := func(flags ...string) *uplinkv1.Draft {
			d.Helper()
			return read[uplinkv1.Draft](writer, append([]string{"drafts", "update", box, made.Id}, flags...)...)
		}
		same := func(got *uplinkv1.Draft, html, text string) {
			d.Helper()
			if got.GetBodyHtml() != html || got.BodyText != text {
				d.Errorf("%q and %q, want %q and %q", got.GetBodyHtml(), got.BodyText, html, text)
			}
			if again := read[uplinkv1.Draft](writer, "drafts", "get", box, made.Id); again.GetBodyHtml() != html || again.BodyText != text {
				d.Errorf("then it is %v", again)
			}
		}
		same(update("--subject", "Plans"), html, "Hello Kim")
		writer.has([]string{"HTML:", "yes", "Hello Kim"}, "drafts", "get", box, made.Id)
		file := filepath.Join(d.TempDir(), "a.html")
		must(d.T, os.WriteFile(file, []byte(other), 0o600))
		same(update("--html-file", file), other, "See this (https://example.org/)")
		same(update("--html", html, "--body", "Own text"), html, "Own text")
		same(update("--body", "Only text"), "", "Only text") // the HTML said something else
		if got := writer.ok("drafts", "get", box, made.Id); strings.Contains(got, "HTML:") {
			d.Error(got)
		}
		same(update("--html", html), html, "Hello Kim")
		same(update("--html", ""), "", "Hello Kim")

		out, errs, code := writer.run(other, "drafts", "create", box, "--from", sender, "--html-file", "-", "--json")
		var piped uplinkv1.Draft
		if code != 0 {
			d.Fatal(errs)
		}
		must(d.T, wire.Unmarshal([]byte(out), &piped))
		if piped.GetBodyHtml() != other {
			d.Errorf("%v", &piped)
		}
		writer.fails("html html-file", "drafts", "update", box, made.Id, "--html", html, "--html-file", file)
		writer.fails("standard input", "drafts", "create", box, "--from", sender, "--body-file", "-", "--html-file", "-")
	})
}
