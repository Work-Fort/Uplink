// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	uplinkv1 "github.com/Work-Fort/Proto/gen/go/workfort/uplink/v1"

	"github.com/Work-Fort/Uplink/internal/infra/cfworkertest"
)

func TestQuarantineInspectAndManualReleaseToMailbox(t *testing.T) {
	each(t, func(d *daemon) {
		d.withFiles()
		secret := cfworkertest.Secret(d.cfg.DB)
		must(d.T, os.WriteFile(filepath.Join(d.cfg.SecretsDir, "cf-main"), []byte(secret), 0o600))
		in := d.admin("201", "POST", "/v1/providers", obj{"name": "In", "adapter_kind": "PROVIDER_ADAPTER_KIND_CLOUDFLARE_EMAIL_WORKER", "credential_ref": "cf-main", "enabled": true})["id"].(string)
		dom := d.admin("201", "POST", "/v1/domains", obj{"domain": "example.com", "inbound_connection_id": in})["id"].(string)
		mailbox := func(name string, more obj) string {
			more["name"], more["mailbox_class"] = name, "MAILBOX_CLASS_HUMAN"
			return d.admin("201", "POST", "/v1/mailboxes", more)["id"].(string)
		}
		team := mailbox("Team", obj{"addresses": []string{"team@example.com"}})
		books, private := mailbox("Books", obj{}), mailbox("Private", obj{"sensitive": true})
		d.allow("keeper", "", "uplink:quarantine:manage")
		d.allow("keeper", books, "uplink:mailbox:read")
		d.allow("keeper", private, "uplink:mailbox:read", "uplink:mailbox:manage")
		d.allow("reader", books, "uplink:mailbox:read")
		keeper := d.person("keeper")

		// The domain isn't verified yet, so nothing proves where these belong.
		for n, raw := range []string{inbound,
			"From: ada@example.org\r\nTo: team@example.com\r\nCc: Lee <lee@example.org>\r\nSubject: Lunch\r\nContent-Type: text/html\r\n\r\n<p>At <b>noon</b></p><script>steal()</script>",
			"From: bo@example.org\r\nTo: team@example.com\r\nSubject: Routed\r\n\r\nLater"} {
			if got := d.webhook("/v1/webhooks/inbound/"+in, cfworkertest.Sign(secret, fmt.Sprintf("event-%016d", n+1), time.Now(), "kim@example.org", "team@example.com", []byte(raw)), []byte(raw)); got != 200 {
				d.Fatal(got)
			}
		}
		list := func() map[string]*uplinkv1.QuarantinedItem {
			out := map[string]*uplinkv1.QuarantinedItem{}
			for _, i := range read[uplinkv1.ListQuarantinedItemsResponse](keeper, "quarantine", "list").Items {
				out[strings.Fields(i.Subject)[0]] = i
			}
			return out
		}
		for deadline := time.Now().Add(15 * time.Second); len(list()) < 3; time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				d.Fatal("the mail doesn't arrive")
			}
		}

		// The list says from whom, for whom and about what.
		items := list()
		harvest, lunch, routed := items["Harvest"], items["Lunch"], items["Routed"]
		if harvest.Reason != uplinkv1.QuarantineReason_QUARANTINE_REASON_ENVELOPE_UNPROVEN || harvest.From.GetAddress() != "kim@example.org" || harvest.From.GetDisplayName() != "Kim" ||
			len(harvest.To) != 1 || harvest.To[0].Address != "team@example.com" {
			d.Fatalf("%v", harvest)
		}
		keeper.has([]string{"FROM", "SUBJECT", "Kim <kim@example.org>", "Lunch"}, "quarantine", "list")

		// A message has its text, and never any HTML.
		m := read[uplinkv1.QuarantinedMessage](keeper, "quarantine", "get", harvest.Id)
		if m.Item.GetId() != harvest.Id || !strings.Contains(m.BodyText, "Bring the") || len(m.Attachments) != 1 || m.Attachments[0].Filename != "list.txt" || m.Attachments[0].Sha256 == "" {
			d.Errorf("%v", m)
		}
		if out := keeper.ok("quarantine", "get", harvest.Id); !strings.Contains(out, "Bring the") || !strings.Contains(out, "list.txt") || !strings.Contains(out, "Claimed recipients:") || strings.ContainsAny(out, "\x1b\x07") {
			d.Errorf("%q", out)
		}
		path := "/v1/quarantine/" + lunch.Id
		got := d.as("keeper", "200", "GET", path, nil)
		if text := got["body_text"]; text != "At noon" || fmt.Sprint(got["claimed_recipients"]) != "[team@example.com lee@example.org]" || strings.Contains(fmt.Sprint(got), "steal") {
			d.Errorf("%v", got)
		}

		// Not without the permission, nor into a mailbox that the caller can't read.
		release := func(to, key string) obj {
			return obj{"expected_revision": "1", "idempotency_key": key, "target_mailbox_id": to}
		}
		d.as("reader", "403 permission_denied", "GET", path, nil)
		d.as("reader", "403 permission_denied", "POST", path+"/reprocess", release(books, "k"))
		d.as("keeper", "404 not_found", "GET", "/v1/quarantine/qua_none", nil)
		d.as("keeper", "404 not_found", "POST", path+"/reprocess", release("mbx_none", "k"))
		d.as("keeper", "404 not_found", "POST", path+"/reprocess", release(team, "k"))
		d.as("keeper", "403 permission_denied", "POST", path+"/reprocess", release(private, "k")) // sensitive
		keeper.fails("permission_denied, HTTP 403", "quarantine", "reprocess", lunch.Id, "--mailbox", private)
		if len(list()) != 3 {
			d.Error("a refused release took something out")
		}

		// Released once, also when it is asked twice.
		for range 2 {
			r := read[uplinkv1.ReprocessQuarantinedResponse](keeper, "quarantine", "reprocess", harvest.Id, "--mailbox", books, "--revision", "1", "--idempotency-key", "one")
			if r.Outcome != uplinkv1.ReprocessOutcome_REPROCESS_OUTCOME_REPROCESSED {
				d.Errorf("%v", r)
			}
		}
		d.allow("keeper", private, "uplink:mailbox:read_sensitive")
		d.as("keeper", "409 idempotency_conflict", "POST", "/v1/quarantine/"+harvest.Id+"/reprocess", release(private, "one"))
		inbox := func(who *person, box string) []*uplinkv1.DeliverySummary {
			d.Helper()
			return read[uplinkv1.ListDeliveriesResponse](who, "mail", "list", box, "--folder", "inbox").Deliveries
		}
		found := inbox(d.person("reader"), books)
		if len(found) != 1 || found[0].From.GetAddress() != "kim@example.org" || found[0].AttachmentCount != 1 ||
			found[0].InboundProvenance != uplinkv1.InboundDeliveryProvenance_INBOUND_DELIVERY_PROVENANCE_UNSPECIFIED {
			d.Fatalf("%v", found)
		}
		if left := list(); len(left) != 2 || left["Harvest"] != nil {
			d.Errorf("%v", left)
		}
		if got := d.as("keeper", "200", "POST", path+"/reprocess", release(private, "k")); got["outcome"] != "REPROCESS_OUTCOME_REPROCESSED" || len(inbox(keeper, private)) != 1 {
			d.Errorf("%v", got)
		}

		// Without a mailbox it goes only where its envelope proves.
		keeper.has([]string{"still_unroutable"}, "quarantine", "reprocess", routed.Id)
		d.admin("200", "POST", "/v1/domains/"+dom+"/verify", obj{"direction": "MAIL_DIRECTION_INBOUND", "expected_revision": d.admin("200", "GET", "/v1/domains/"+dom, nil)["revision"]})
		d.allow("keeper", team, "uplink:mailbox:read")
		keeper.has([]string{"Outcome:", "reprocessed"}, "quarantine", "reprocess", routed.Id)
		if found := inbox(keeper, team); len(found) != 1 || found[0].InboundProvenance != uplinkv1.InboundDeliveryProvenance_INBOUND_DELIVERY_PROVENANCE_ENVELOPE_VERIFIED || len(list()) != 0 {
			d.Errorf("%v", found)
		}
	})
}
