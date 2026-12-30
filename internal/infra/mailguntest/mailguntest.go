// SPDX-License-Identifier: Apache-2.0

// Package mailguntest stands for the parts of Mailgun that its adapter calls. Only
// tests import it.
package mailguntest

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptrace"
	"net/mail"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Credential is a synthetic secret for the adapter.
func Credential(apiKey, signingKey, region string) string {
	out, _ := json.Marshal(map[string]string{"api_key": apiKey, "webhook_signing_key": signingKey, "region": region}) // strings always work
	return string(out)
}

// Object is JSON.
type Object = map[string]any

// Sent is a message that Mailgun took.
type Sent struct {
	Domain, ID string // the ID has no brackets
	To         []string
	Raw        []byte
	Fields     []string // the names of all fields
}

// Server is an http.RoundTripper that answers for the API of both regions.
type Server struct {
	mu      sync.Mutex
	calls   []string
	auth    []string
	sent    []Sent
	domains map[string]Object
	stored  map[string]Object
	logs    []Object
	queries []Object
	refuse  func(r *http.Request) (*http.Response, error)
	dead    bool
}

// New returns a Server.
func New() *Server { return &Server{domains: map[string]Object{}, stored: map[string]Object{}} }

func (s *Server) locked(f func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f()
}

// Calls are "METHOD host/path" of each request so far.
func (s *Server) Calls() (out []string) {
	s.locked(func() { out = append(out, s.calls...) })
	return out
}

// Keys are the API keys of the requests so far.
func (s *Server) Keys() (out []string) {
	s.locked(func() { out = append(out, s.auth...) })
	return out
}

// Sent are the messages so far.
func (s *Server) Sent() (out []Sent) {
	s.locked(func() { out = append(out, s.sent...) })
	return out
}

// Queries are the bodies of the calls of the Logs API so far.
func (s *Server) Queries() (out []Object) {
	s.locked(func() { out = append(out, s.queries...) })
	return out
}

// Refuse sets what answers instead, when it returns something. nil ends that.
func (s *Server) Refuse(f func(r *http.Request) (*http.Response, error)) {
	s.locked(func() { s.refuse = f })
}

// Unreachable makes every connection fail, or not.
func (s *Server) Unreachable(dead bool) { s.locked(func() { s.dead = dead }) }

// SetDomain sets the answer for a domain.
func (s *Server) SetDomain(name string, is Object) { s.locked(func() { s.domains[name] = is }) }

// Store keeps a message as store() does. Like Mailgun it shows the To header as the
// recipients.
func (s *Server) Store(domain, key string, raw []byte) {
	to := ""
	if m, err := mail.ReadMessage(bytes.NewReader(raw)); err == nil {
		to = m.Header.Get("To")
	}
	s.locked(func() { s.stored[domain+"/"+key] = Object{"body-mime": string(raw), "recipients": to} })
}

// Log adds an event to the logs. The API returns all of them whatever is asked for,
// so that a test sees what the adapter lets pass.
func (s *Server) Log(items ...Object) { s.locked(func() { s.logs = append(s.logs, items...) }) }

// Item is an event of the logs, with these other fields.
func Item(id, event, messageID, recipient string, at time.Time, more Object) Object {
	_, name, _ := strings.Cut(messageID, "@")
	out := Object{"id": id, "event": event, "@timestamp": at.UTC().Format(time.RFC3339Nano), "recipient": recipient, "domain": Object{"name": name},
		"message": Object{"headers": Object{"message-id": messageID}},
		"flags":   Object{"is-authenticated": true, "is-routed": false, "is-test-mode": false, "is-system-test": false}}
	maps.Copy(out, more)
	return out
}

// Answer makes a response.
func Answer(status int, header http.Header, body any) *http.Response {
	raw, _ := json.Marshal(body) // tests only have what works
	if header == nil {
		header = http.Header{}
	}
	return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(bytes.NewReader(raw)), ContentLength: int64(len(raw)), ProtoMajor: 1, ProtoMinor: 1}
}

// RoundTrip implements http.RoundTripper.
func (s *Server) RoundTrip(r *http.Request) (*http.Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var body []byte
	if r.Body != nil {
		var err error
		if body, err = io.ReadAll(r.Body); err != nil {
			return nil, err
		}
		_ = r.Body.Close()
	}
	_, key, _ := r.BasicAuth()
	s.calls, s.auth = append(s.calls, r.Method+" "+r.URL.Host+r.URL.Path), append(s.auth, key)
	if s.dead {
		return nil, errors.New("no route to host")
	}
	if t := httptrace.ContextClientTrace(r.Context()); t != nil && t.GotConn != nil {
		t.GotConn(httptrace.GotConnInfo{})
	}
	res, err := s.answer(r, body)
	if res != nil {
		res.Request = r
	}
	return res, err
}

func (s *Server) answer(r *http.Request, body []byte) (*http.Response, error) {
	if r.URL.Host != "api.mailgun.net" && r.URL.Host != "api.eu.mailgun.net" {
		return nil, fmt.Errorf("nothing may call %s", r.URL.Host)
	}
	if s.refuse != nil {
		if res, err := s.refuse(r); res != nil || err != nil {
			return res, err
		}
	}
	missing := Answer(404, nil, Object{"message": "not found"})
	name, isSend := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/v3/"), "/messages.mime")
	switch {
	case r.Method == http.MethodPost && isSend:
		m, err := take(r, body)
		if err != nil {
			return Answer(400, nil, Object{"message": "malformed"}), nil
		}
		m.Domain = name
		s.sent = append(s.sent, m)
		return Answer(200, nil, Object{"id": "<" + m.ID + ">", "message": "Queued. Thank you."}), nil
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v4/domains/"):
		if d, ok := s.domains[strings.TrimPrefix(r.URL.Path, "/v4/domains/")]; ok {
			return Answer(200, nil, d), nil
		}
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v3/domains/") && r.Header.Get("Accept") == "message/rfc2822":
		of, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v3/domains/"), "/messages/")
		if m, ok := s.stored[of+"/"+key]; ok {
			return Answer(200, nil, m), nil
		}
	case r.Method == http.MethodPost && r.URL.Path == "/v1/analytics/logs":
		return s.search(body), nil
	}
	return missing, nil
}

func (s *Server) search(body []byte) *http.Response {
	var raw Object
	var q struct {
		Pagination struct {
			Token string
			Limit int
		}
	}
	if json.Unmarshal(body, &raw) != nil || json.Unmarshal(body, &q) != nil || q.Pagination.Limit < 1 {
		return Answer(400, nil, Object{"message": "malformed"})
	}
	s.queries = append(s.queries, raw)
	from, _ := strconv.Atoi(q.Pagination.Token) // the first page has none
	to := min(from+q.Pagination.Limit, len(s.logs))
	next := ""
	if to < len(s.logs) {
		next = strconv.Itoa(to)
	}
	return Answer(200, nil, Object{"items": append([]Object{}, s.logs[from:to]...), "pagination": Object{"next": next}})
}

func take(r *http.Request, body []byte) (m Sent, err error) {
	_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		return m, err
	}
	parts := multipart.NewReader(bytes.NewReader(body), params["boundary"])
	for {
		p, err := parts.NextPart()
		if errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return m, err
		}
		data, err := io.ReadAll(p)
		if err != nil {
			return m, err
		}
		m.Fields = append(m.Fields, p.FormName())
		switch p.FormName() {
		case "to":
			m.To = append(m.To, string(data))
		case "message":
			m.Raw = data
		}
	}
	msg, err := mail.ReadMessage(bytes.NewReader(m.Raw))
	if err != nil {
		return m, err
	}
	m.ID = strings.Trim(msg.Header.Get("Message-Id"), "<>")
	return m, nil
}

// Signature is what Mailgun signs: a time and a token, and nothing of the body.
type Signature struct{ Timestamp, Token, Signature string }

// Sign makes a new token.
func Sign(key string, at time.Time) Signature {
	random := make([]byte, 25)
	_, _ = rand.Read(random) // never fails
	s := Signature{Timestamp: strconv.FormatInt(at.Unix(), 10), Token: hex.EncodeToString(random)}
	mac := hmac.New(sha256.New, []byte(key))
	_, _ = mac.Write([]byte(s.Timestamp + s.Token)) // never fails
	s.Signature = hex.EncodeToString(mac.Sum(nil))
	return s
}

// Webhook is a call with JSON.
func Webhook(s Signature, data Object) (http.Header, []byte) {
	body, _ := json.Marshal(Object{"signature": Object{"timestamp": s.Timestamp, "token": s.Token, "signature": s.Signature}, "event-data": data}) // always works
	return http.Header{"Content-Type": {"application/json"}}, body
}

// Event is what a webhook says of a sent message.
func Event(id, event, messageID, recipient string) Object {
	return Object{"id": id, "event": event, "recipient": recipient, "severity": "permanent", "message": Object{"headers": Object{"message-id": messageID}}}
}

// Notice is a call with a form, as store() and forward() make it.
func Notice(s Signature, fields map[string]string) (http.Header, []byte) {
	v := url.Values{"timestamp": {s.Timestamp}, "token": {s.Token}, "signature": {s.Signature}}
	for k, one := range fields {
		v.Set(k, one)
	}
	return http.Header{"Content-Type": {"application/x-www-form-urlencoded"}}, []byte(v.Encode())
}
