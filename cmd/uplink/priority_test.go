// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	uplinkv1 "github.com/Work-Fort/Proto/gen/go/workfort/uplink/v1"

	"github.com/Work-Fort/Uplink/internal/infra/cfworkertest"
)

// Mail is sorted as it arrives by its headers alone. A person, or an agent with a
// direct grant, can change that, by the API and by the commands.
func TestPriorityInboxSignalsAndAgentTriage(t *testing.T) {
	each(t, func(d *daemon) {
		d.withFiles() // mail in quarantine is stored there
		secret := cfworkertest.Secret(d.cfg.DB)
		must(d.T, os.WriteFile(filepath.Join(d.cfg.SecretsDir, "cf-main"), []byte(secret), 0o600))
		in := d.admin("201", "POST", "/v1/providers", obj{"name": "In", "adapter_kind": "PROVIDER_ADAPTER_KIND_CLOUDFLARE_EMAIL_WORKER", "credential_ref": "cf-main", "enabled": true})["id"].(string)
		dom := d.admin("201", "POST", "/v1/domains", obj{"domain": "example.com", "inbound_connection_id": in})["id"].(string)
		box := d.admin("201", "POST", "/v1/mailboxes", obj{"name": "Team", "mailbox_class": "MAILBOX_CLASS_HUMAN", "addresses": []string{"team@example.com"}})["id"].(string)
		d.allow("reader", box, "uplink:mailbox:read")
		allowAgent := func(permission string) {
			policy := d.admin("200", "GET", "/v1/policy/shared", nil)["snapshot"].(obj)["policy"].(obj)
			policy["rules"] = append(policy["rules"].([]any), obj{"principals": []string{"agent:agt_1"}, "grants": []obj{{"permission": permission, "scope": obj{"mailbox": box}}}})
			d.admin("200", "PUT", "/v1/policy/shared", obj{"draft": obj{"policy": policy}})
		}
		allowAgent("uplink:mailbox:read")
		agent := d.agent(box)

		events := 0
		send := func(from, header, subject string) {
			d.Helper()
			events++
			raw := []byte("From: " + from + "\r\n" + header + "\r\nSubject: " + subject + "\r\n\r\nHello")
			if got := d.webhook("/v1/webhooks/inbound/"+in, cfworkertest.Sign(secret, fmt.Sprintf("event-%016d", events), time.Now(), "bounce@example.org", "team@example.com", raw), raw); got != 200 {
				d.Fatal(got)
			}
		}
		send("kim@example.org", "To: team@example.com", "Proof") // which proves that the domain receives
		// Once the domain is verified, this one would be delivered too.
		d.allow("keeper", "", "uplink:quarantine:manage")
		for deadline := time.Now().Add(15 * time.Second); len(d.as("keeper", "200", "GET", "/v1/quarantine", nil)) == 0; time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				d.Fatal("the mail isn't quarantined")
			}
		}
		current := d.admin("200", "GET", "/v1/domains/"+dom, nil)
		d.admin("200", "POST", "/v1/domains/"+dom+"/verify", obj{"direction": "MAIL_DIRECTION_INBOUND", "expected_revision": current["revision"]})

		path := "/v1/mailboxes/" + box + "/deliveries"
		// arrived waits for the mail with a subject.
		arrived := func(subject string) obj {
			d.Helper()
			for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(20 * time.Millisecond) {
				list, _ := d.as("reader", "200", "GET", path+"?page_size=100", nil)["deliveries"].([]any)
				for _, one := range list {
					if one := one.(obj); one["subject"] == subject {
						return one
					}
				}
				if time.Now().After(deadline) {
					d.Fatalf("%q doesn't arrive", subject)
				}
			}
		}

		// (1) The signals.
		const direct = "To: Team <Team@example.com>"
		signals := []struct {
			subject, from, header string
			important             bool
		}{
			{"direct", "kim@example.org", direct, true},
			{"by hand", "kim@example.org", direct + "\r\nAuto-Submitted: no", true},
			{"newsletter", "news@example.org", direct + "\r\nList-Unsubscribe: <https://example.org/u>", false},
			{"list", "ada@example.org", direct + "\r\nList-Id: <all.example.org>", false},
			{"bulk", "ada@example.org", direct + "\r\nPrecedence: Bulk", false},
			{"junk", "ada@example.org", direct + "\r\nPrecedence: junk", false},
			{"robot", "ada@example.org", direct + "\r\nAuto-Submitted: auto-generated; x=y", false},
			{"nobody reads", "No-Reply@example.org", direct, false},
			{"nobody answers", "donotreply+7@example.org", direct, false},
			{"copy", "ada@example.org", "To: bo@example.org\r\nCc: team@example.com", false},
			{"blind copy", "ada@example.org", "To: bo@example.org", false},
		}
		var important []string
		for _, s := range signals {
			send(s.from, s.header, s.subject)
		}
		for _, s := range signals {
			if got := arrived(s.subject)["is_important"]; got != s.important {
				d.Errorf("%s: is_important is %v, want %v", s.subject, got, s.important)
			}
			if s.important {
				important = append(important, s.subject)
			}
		}

		// (3) The filter, by the API and by the command, also with others and in pages.
		reader := d.person("reader")
		same := func(want ...string) {
			d.Helper()
			var byAPI, byCLI []string
			list, _ := d.as("reader", "200", "GET", path+"?important_only=true&folder=DELIVERY_FOLDER_INBOX", nil)["deliveries"].([]any)
			for _, one := range list {
				byAPI = append(byAPI, one.(obj)["subject"].(string))
			}
			for token := ""; ; {
				page := read[uplinkv1.ListDeliveriesResponse](reader, "mail", "list", box, "--important", "--page-size", "1", "--page-token", token)
				for _, one := range page.Deliveries {
					byCLI = append(byCLI, one.Subject)
				}
				if token = page.NextPageToken; token == "" {
					break
				}
			}
			slices.Sort(want)
			slices.Sort(byAPI)
			slices.Sort(byCLI)
			if !slices.Equal(byAPI, want) || !slices.Equal(byCLI, want) {
				d.Errorf("important are %q by the API and %q by the command, want %q", byAPI, byCLI, want)
			}
		}
		same(important...)
		if all := d.as("reader", "200", "GET", path+"?important_only=false", nil)["deliveries"].([]any); len(all) != len(signals) {
			d.Errorf("%d without the filter, want %d", len(all), len(signals))
		}

		// (2) People and an agent with a direct grant change it, and nobody else.
		copied, plain := arrived("copy"), arrived("direct")
		id, other := copied["id"].(string), plain["id"].(string)
		if got := d.as("reader", "200", "PATCH", path+"/"+id, obj{"expected_revision": copied["revision"], "is_important": true}); got["is_important"] != true || got["revision"] != "2" {
			d.Errorf("%v", got)
		}
		same(append(important, "copy")...)
		reader.has([]string{"Important:", "no"}, "mail", "update", box, id, "--not-important")
		same(important...)
		if got := read[uplinkv1.Delivery](agent, "mail", "update", box, id, "--important"); !got.GetIsImportant() {
			d.Errorf("%v", got)
		}
		if got := read[uplinkv1.Delivery](agent, "mail", "update", box, other, "--not-important"); got.GetIsImportant() || got.GetIsRead() {
			d.Errorf("%v", got)
		}
		same("by hand", "copy")
		if out := agent.ok("mail", "list", box, "--important"); !strings.Contains(out, "important") || strings.Contains(out, "newsletter") {
			d.Error(out)
		}
		reader.fails("important not-important", "mail", "update", box, id, "--important", "--not-important")
		d.as("nobody", "404 not_found", "PATCH", path+"/"+id, obj{"expected_revision": "4", "is_important": false})
		d.person("nobody").fails("HTTP 404", "mail", "update", box, id, "--not-important")

		// What the person said last of a sender counts for later mail, and what the
		// agent said doesn't: ada isn't important, and kim still is.
		send("Ada <ADA@example.org>", direct, "ada again")
		send("kim@example.org", direct, "kim again")
		if ada, kim := arrived("ada again")["is_important"], arrived("kim again")["is_important"]; ada != false || kim != true {
			d.Errorf("ada %v and kim %v", ada, kim)
		}
		news := arrived("newsletter")
		d.as("reader", "200", "PATCH", path+"/"+news["id"].(string), obj{"expected_revision": news["revision"], "is_important": true})
		send("news@example.org", direct+"\r\nList-Id: <n.example.org>", "wanted news")
		if got := arrived("wanted news")["is_important"]; got != true {
			d.Errorf("is_important of a sender that was marked is %v", got)
		}

		d.as("reader", "200", "PATCH", path+"/"+other, obj{"expected_revision": "2", "is_starred": true})
		// Also by the command, for a person and the agent.
		for _, who := range []*person{reader, agent} {
			got := read[uplinkv1.ListDeliveriesResponse](who, "mail", "list", box, "--starred").Deliveries
			if len(got) != 1 || got[0].Id != other || !got[0].GetIsStarred() || got[0].GetSnippet() != "Hello" {
				d.Errorf("starred are %v by the command", got)
			}
			if got := read[uplinkv1.ListDeliveriesResponse](who, "mail", "list", box, "--starred", "--important").Deliveries; len(got) != 0 {
				d.Errorf("starred and important are %v by the command", got)
			}
		}
		if list := d.as("reader", "200", "GET", path+"?starred_only=true", nil)["deliveries"].([]any); len(list) != 1 || list[0].(obj)["id"] != other {
			d.Errorf("starred are %v", list)
		}
		if list := d.as("reader", "200", "GET", path+"?starred_only=true&important_only=true", nil)["deliveries"]; list != nil {
			d.Errorf("starred and important are %v", list)
		}

		// Without its grant the agent is a stranger.
		policy := d.admin("200", "GET", "/v1/policy/shared", nil)["snapshot"].(obj)["policy"].(obj)
		policy["rules"] = slices.DeleteFunc(policy["rules"].([]any), func(r any) bool { return r.(obj)["principals"].([]any)[0] == "agent:agt_1" })
		d.admin("200", "PUT", "/v1/policy/shared", obj{"draft": obj{"policy": policy}})
		agent.fails("HTTP 404", "mail", "update", box, id, "--not-important")
		agent.fails("HTTP 404", "mail", "list", box, "--important")
		if got := arrived("copy")["is_important"]; got != true {
			d.Errorf("a refused change was made: %v", got)
		}
	})
}
