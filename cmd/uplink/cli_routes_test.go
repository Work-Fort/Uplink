// SPDX-License-Identifier: Apache-2.0

package main

import (
	"iter"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// commandOf is the command for each route that people and agents use.
var commandOf = map[string]string{
	"GET /v1/providers":                                                  "providers list",
	"POST /v1/providers":                                                 "providers create",
	"GET /v1/providers/{id}":                                             "providers get",
	"PATCH /v1/providers/{id}":                                           "providers update",
	"DELETE /v1/providers/{id}":                                          "providers delete",
	"GET /v1/providers/{id}/quota":                                       "providers quota",
	"GET /v1/providers/{id}/inbox-import":                                "inbox-import get",
	"POST /v1/providers/{id}/inbox-import/preview":                       "inbox-import preview",
	"PUT /v1/providers/{id}/inbox-import":                                "inbox-import set",
	"POST /v1/providers/{id}/inbox-import/revoke":                        "inbox-import revoke",
	"GET /v1/domains":                                                    "domains list",
	"POST /v1/domains":                                                   "domains create",
	"GET /v1/domains/{id}":                                               "domains get",
	"PATCH /v1/domains/{id}":                                             "domains update",
	"DELETE /v1/domains/{id}":                                            "domains delete",
	"POST /v1/domains/{id}/verify":                                       "domains verify",
	"GET /v1/sender-identities":                                          "senders list",
	"POST /v1/sender-identities":                                         "senders create",
	"PATCH /v1/sender-identities/{id}":                                   "senders update",
	"DELETE /v1/sender-identities/{id}":                                  "senders delete",
	"GET /v1/suppressions":                                               "suppressions list",
	"POST /v1/suppressions":                                              "suppressions create",
	"DELETE /v1/suppressions/{id}":                                       "suppressions delete",
	"GET /v1/mailboxes":                                                  "mailboxes list",
	"POST /v1/mailboxes":                                                 "mailboxes create",
	"GET /v1/mailboxes/{id}":                                             "mailboxes get",
	"PATCH /v1/mailboxes/{id}":                                           "mailboxes update",
	"GET /v1/mailboxes/{id}/quota":                                       "mailboxes quota",
	"GET /v1/mailboxes/{id}/send-authorizations":                         "sending list",
	"POST /v1/mailboxes/{id}/send-authorizations":                        "sending create",
	"GET /v1/mailboxes/{id}/send-authorizations/{authorization}":         "sending get",
	"PUT /v1/mailboxes/{id}/send-authorizations/{authorization}":         "sending update",
	"POST /v1/mailboxes/{id}/send-authorizations/{authorization}/revoke": "sending revoke",
	"GET /v1/mailboxes/{id}/send-authorizations/{authorization}/usage":   "sending usage",
	"GET /v1/mailboxes/{id}/deliveries":                                  "mail list",
	"GET /v1/mailboxes/{id}/deliveries/{delivery}":                       "mail get",
	"PATCH /v1/mailboxes/{id}/deliveries/{delivery}":                     "mail update",
	"POST /v1/mailboxes/{id}/deliveries/{delivery}/attachments/{attachment}/download-link": "mail download",
	"GET /v1/mailboxes/{id}/drafts":                                                 "drafts list",
	"POST /v1/mailboxes/{id}/drafts":                                                "drafts create",
	"GET /v1/mailboxes/{id}/drafts/{draft}":                                         "drafts get",
	"PUT /v1/mailboxes/{id}/drafts/{draft}":                                         "drafts update",
	"DELETE /v1/mailboxes/{id}/drafts/{draft}":                                      "drafts delete",
	"POST /v1/mailboxes/{id}/drafts/{draft}/attachments/upload-intent":              "drafts attach",
	"POST /v1/mailboxes/{id}/drafts/{draft}/attachments/{attachment}/finalize":      "drafts attach",
	"DELETE /v1/mailboxes/{id}/drafts/{draft}/attachments/{attachment}":             "drafts detach",
	"POST /v1/mailboxes/{id}/drafts/{draft}/attachments/{attachment}/download-link": "drafts download",
	"POST /v1/mailboxes/{id}/drafts/{draft}/request-review":                         "drafts request-review",
	"POST /v1/mailboxes/{id}/drafts/{draft}/submit":                                 "drafts submit",
	"POST /v1/mailboxes/{id}/drafts/{draft}/submit-authorized":                      "drafts submit",
	"GET /v1/mailboxes/{id}/submissions":                                            "submissions list",
	"GET /v1/mailboxes/{id}/submissions/{submission}":                               "submissions get",
	"GET /v1/quarantine":                                                            "quarantine list",
	"GET /v1/quarantine/{id}":                                                       "quarantine get",
	"POST /v1/quarantine/{id}/discard":                                              "quarantine discard",
	"POST /v1/quarantine/{id}/reprocess":                                            "quarantine reprocess",
	"GET /v1/events":                                                                "events list",
	"GET /v1/storage/usage":                                                         "storage usage",
	"GET /v1/policy/shared/capabilities":                                            "policy capabilities",
	"GET /v1/policy/shared":                                                         "policy get",
	"PUT /v1/policy/shared":                                                         "policy set",
	"POST /v1/policy/shared/validate":                                               "policy validate",
	"POST /v1/policy/shared/eval":                                                   "policy eval",
	"GET /v1/policy/shared/revisions":                                               "policy revisions",
	"GET /v1/policy/shared/revisions/{revision}":                                    "policy revision",
	"POST /v1/policy/shared/rollback":                                               "policy rollback",
}

// uiOnly are the routes that only the web UI has a use for: what a person folded there.
var uiOnly = map[string]bool{
	"GET /v1/preferences": true,
	"PUT /v1/preferences": true,
}

// A new route needs a command too, and an entry above.
func TestEveryRouteHasACommand(t *testing.T) {
	files, err := filepath.Glob("../../internal/infra/httpapi/*.go")
	must(t, err)
	// How the source writes the routes.
	route := regexp.MustCompile(`(?:s\.handle|consent)\(("(?:GET|POST|PUT|PATCH|DELETE) .*?), func\(`)
	names := map[string]string{"box": "/v1/mailboxes/{id}", "draft": "/v1/mailboxes/{id}/drafts/{draft}", "all": "/v1/mailboxes/{id}/send-authorizations",
		"one": "/v1/mailboxes/{id}/send-authorizations/{authorization}", "policyBase": "/v1/policy/shared"}
	found := map[string]bool{}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(file)
		must(t, err)
		for _, m := range route.FindAllStringSubmatch(string(raw), -1) {
			pattern := ""
			for part := range strings.SplitSeq(m[1], "+") {
				if text, quoted := strings.CutPrefix(part, `"`); quoted {
					pattern += strings.TrimSuffix(text, `"`)
				} else if name, known := names[part]; known {
					pattern += name
				} else {
					t.Fatalf("%s: what is %s?", file, part)
				}
			}
			found[pattern] = true
			if uiOnly[pattern] {
				continue
			}
			command := commandOf[pattern]
			if command == "" {
				t.Errorf("%s has no command", pattern)
				continue
			}
			if cmd, _, err := rootCommand().Find(strings.Fields(command)); err != nil || cmd.CommandPath() != "uplink "+command {
				t.Errorf("%s: there is no command %q", pattern, command)
			}
		}
	}
	for _, routes := range []iter.Seq[string]{maps.Keys(commandOf), maps.Keys(uiOnly)} {
		for pattern := range routes {
			if !found[pattern] {
				t.Errorf("there is no route %s", pattern)
			}
		}
	}
}
