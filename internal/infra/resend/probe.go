// SPDX-License-Identifier: Apache-2.0

package resend

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/Work-Fort/Uplink/internal/domain"
)

const (
	probeEvery = 3 * time.Second
	// probeSubject starts the subject of every probe, so that a person knows them.
	probeSubject = "Uplink envelope probe "
)

// ProbeMessage is one test message: who its envelope is for, and what it claims.
type ProbeMessage struct {
	Case     string
	Envelope []string
	Token    string
	Data     []byte
}

// ProbeSender hands a message to the mail server of the test domain.
type ProbeSender func(ctx context.Context, from string, to []string, data []byte) error

// ProbeMessages makes the cases for a domain that receives through Resend. from
// and outsider are addresses of the tester elsewhere; nothing is sent to outsider.
func ProbeMessages(name, from, outsider string) ([]ProbeMessage, error) {
	name, err := domain.NormalizeDomain("domain", name)
	if err != nil {
		return nil, err
	}
	for field, a := range map[string]*string{"from": &from, "outsider": &outsider} {
		normal, in, err := domain.NormalizeAddress(field, *a)
		if err != nil {
			return nil, err
		}
		if field == "outsider" && in == name {
			return nil, domain.Invalid(field, "it must be in another domain")
		}
		*a = normal
	}
	run := strings.ToLower(rand.Text()[:10])
	box := func(s string) string { return "probe-" + s + "-" + run + "@" + name }
	var out []ProbeMessage
	add := func(what string, envelope []string, headers ...string) {
		token := strings.ToLower(rand.Text())
		lines := append(headers, "From: "+from, "Subject: "+probeSubject+token, "Message-ID: <"+token+"@"+name+">",
			"Date: "+time.Now().UTC().Format(time.RFC1123Z), "MIME-Version: 1.0", "Content-Type: text/plain; charset=utf-8", "", "A test of "+what+".", "")
		out = append(out, ProbeMessage{what, envelope, token, []byte(strings.Join(lines, "\r\n"))})
	}
	forged := func(to string) string {
		return "Received: from mail.example.net by mx.example.net with ESMTP id probe for <" + to + ">; " + time.Now().UTC().Format(time.RFC1123Z)
	}
	add("a plain message", []string{box("plain")}, "To: "+box("plain"))
	add("Bcc only", []string{box("bcc")}, "To: "+outsider)
	add("an external forward", []string{box("forward")}, forged(outsider), "To: "+outsider)
	add("a forged To", []string{box("real")}, "To: "+box("victim"))
	add("a forged Received", []string{box("real2")}, forged(box("victim2")), "To: "+box("real2"))
	add("several recipients of one domain", []string{box("one"), box("two")}, "To: "+box("one"))
	return out, nil
}

// probeFields are what Resend shows of a message that could be its envelope.
var probeFields = []struct {
	name string
	of   func(named) []string
}{
	{"to", func(n named) []string { return n.To }},
	{"bcc", func(n named) []string { return n.Bcc }},
	{"received_for", func(n named) []string { return n.ReceivedFor }},
	{"to+cc+bcc", func(n named) []string { return slices.Concat(n.To, n.Cc, n.Bcc) }},
}

// ProbeResult says for one case which fields were exactly the envelope.
type ProbeResult struct {
	Case string
	// Copies is how many messages Resend made of it.
	Copies int
	Exact  map[string]bool
}

// ProbeFields are the names in ProbeResult.Exact, in order.
func ProbeFields() (out []string) {
	for _, f := range probeFields {
		out = append(out, f.name)
	}
	return out
}

// Exact returns the fields that were the envelope in every case. A missing
// message proves nothing, so then there are none.
func Exact(results []ProbeResult) (out []string) {
	for _, f := range ProbeFields() {
		if len(results) > 0 && !slices.ContainsFunc(results, func(r ProbeResult) bool { return !r.Exact[f] }) {
			out = append(out, f)
		}
	}
	return out
}

func normalized(list []string) []string {
	out := make([]string, 0, len(list))
	for _, a := range list {
		out = append(out, strings.ToLower(bare(a)))
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// judge compares what the copies of a message name together with its envelope.
func judge(p ProbeMessage, copies []named) ProbeResult {
	r := ProbeResult{Case: p.Case, Copies: len(copies), Exact: map[string]bool{}}
	for _, f := range probeFields {
		var all []string
		for _, c := range copies {
			all = append(all, f.of(c)...)
		}
		r.Exact[f.name] = len(copies) > 0 && slices.Equal(normalized(all), normalized(p.Envelope))
	}
	return r
}

// Probe sends the messages, and reads what Resend's receiving API shows of them
// until all are there or wait is over. It changes nothing in Uplink.
func (a *Adapter) Probe(ctx context.Context, key domain.Secret, from string, messages []ProbeMessage, send ProbeSender, wait time.Duration) ([]ProbeResult, error) {
	for _, p := range messages {
		if err := send(ctx, from, p.Envelope, p.Data); err != nil {
			return nil, fmt.Errorf("send %s: %w", p.Case, err)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	found := map[string]map[string]named{} // by token and ID
	settled := false
	for {
		err := a.look(ctx, key, messages, found)
		var throttled *domain.ThrottledError
		if err != nil && !errors.As(err, &throttled) && ctx.Err() == nil {
			return nil, err
		}
		if len(found) == len(messages) && settled {
			break
		}
		settled = len(found) == len(messages) // once more, for further copies
		select {
		case <-ctx.Done():
		case <-time.After(probeEvery):
			continue
		}
		break
	}
	var out []ProbeResult
	for _, p := range messages {
		var copies []named
		for _, c := range found[p.Token] {
			copies = append(copies, c)
		}
		out = append(out, judge(p, copies))
	}
	return out, nil
}

// look adds the probes among the newest messages to found.
func (a *Adapter) look(ctx context.Context, key domain.Secret, messages []ProbeMessage, found map[string]map[string]named) error {
	var list struct {
		Data []struct{ ID, Subject string }
	}
	if err := a.call(ctx, key, http.MethodGet, "/emails/receiving?limit=100", nil, nil, &list, maxDescription); err != nil {
		return err
	}
	for _, d := range list.Data {
		token, ok := strings.CutPrefix(d.Subject, probeSubject)
		if !ok || !emailID.MatchString(d.ID) || !slices.ContainsFunc(messages, func(p ProbeMessage) bool { return p.Token == token }) {
			continue
		}
		if _, known := found[token][d.ID]; known {
			continue
		}
		var r received
		if err := a.call(ctx, key, http.MethodGet, "/emails/receiving/"+url.PathEscape(d.ID)+"?html_format=cid", nil, nil, &r, maxDescription); err != nil {
			return err
		}
		if found[token] == nil {
			found[token] = map[string]named{}
		}
		found[token][d.ID] = r.named
	}
	return nil
}
