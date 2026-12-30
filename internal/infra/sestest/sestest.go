// SPDX-License-Identifier: Apache-2.0

// Package sestest stands for the parts of AWS that the SES adapter calls. Only
// tests import it.
package sestest

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1" //nolint:gosec // as SNS signs
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Where the account is.
const (
	Region  = "eu-west-1"
	Topic   = "arn:aws:sns:eu-west-1:111122223333:uplink"
	CertURL = "https://sns.eu-west-1.amazonaws.com/SimpleNotificationService-0a1b.pem"
)

// Credential is a synthetic secret for the adapter, with these other settings.
func Credential(more map[string]string) string {
	all := map[string]string{"region": Region, "access_key_id": "synthetic-id", "secret_access_key": "synthetic-key", "sns_topic_arn": Topic}
	for k, v := range more {
		all[k] = v
	}
	out, _ := json.Marshal(all) // strings always work
	return string(out)
}

// Sent is a message that SES took.
type Sent struct {
	ID          string
	Raw         []byte
	To, Cc, Bcc []string
	Tags        map[string]string
	Set         string
}

// AWS is an http.RoundTripper that answers for the hosts of AWS in Region.
type AWS struct {
	mu         sync.Mutex
	key        *rsa.PrivateKey
	calls      []string
	auth       []string
	sent       []Sent
	identities map[string]map[string]any
	refuse     func(r *http.Request) (*http.Response, error)
	dead       bool
}

// New returns an AWS.
func New() *AWS {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return &AWS{key: key, identities: map[string]map[string]any{}}
}

// Calls are "METHOD host/path" of each request so far.
func (a *AWS) Calls() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.calls...)
}

// LastAuthorization is the header of the last request.
func (a *AWS) LastAuthorization() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.auth[len(a.auth)-1]
}

// Sent are the messages so far.
func (a *AWS) Sent() []Sent {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]Sent(nil), a.sent...)
}

// Refuse sets what answers instead, when it returns something. nil ends that.
func (a *AWS) Refuse(f func(r *http.Request) (*http.Response, error)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.refuse = f
}

// Unreachable makes every connection fail, or not.
func (a *AWS) Unreachable(dead bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.dead = dead
}

// SetIdentity sets what SES says of a domain.
func (a *AWS) SetIdentity(name string, is map[string]any) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.identities[name] = is
}

// Answer makes a response. An error of AWS has its kind in a header.
func Answer(status int, kind, body string) *http.Response {
	h := http.Header{"Content-Type": {"application/json"}}
	if kind != "" {
		h.Set("X-Amzn-Errortype", kind)
	}
	return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body)), ProtoMajor: 1, ProtoMinor: 1}
}

// Error is a refusal with a message.
func Error(status int, kind, message string) *http.Response {
	body, _ := json.Marshal(map[string]string{"message": message})
	return Answer(status, kind, string(body))
}

// RoundTrip implements http.RoundTripper.
func (a *AWS) RoundTrip(r *http.Request) (*http.Response, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	var body []byte
	if r.Body != nil {
		var err error
		if body, err = io.ReadAll(r.Body); err != nil {
			return nil, err
		}
		_ = r.Body.Close()
	}
	a.calls = append(a.calls, r.Method+" "+r.URL.Host+r.URL.Path)
	a.auth = append(a.auth, r.Header.Get("Authorization"))
	if a.dead {
		return nil, errors.New("no route to host")
	}
	if t := httptrace.ContextClientTrace(r.Context()); t != nil && t.GotConn != nil {
		t.GotConn(httptrace.GotConnInfo{})
	}
	res, err := a.answer(r, body)
	if res != nil {
		res.Request = r
	}
	return res, err
}

func (a *AWS) answer(r *http.Request, body []byte) (*http.Response, error) {
	if a.refuse != nil {
		if res, err := a.refuse(r); res != nil || err != nil {
			return res, err
		}
	}
	switch r.URL.Host {
	case "email." + Region + ".amazonaws.com":
		return a.ses(r, body), nil
	case "sts." + Region + ".amazonaws.com":
		return Answer(200, "", `<AssumeRoleResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><AssumeRoleResult><Credentials><AccessKeyId>role-id</AccessKeyId>`+
			`<SecretAccessKey>role-key</SecretAccessKey><SessionToken>role-session</SessionToken><Expiration>`+time.Now().Add(time.Hour).UTC().Format(time.RFC3339)+
			`</Expiration></Credentials></AssumeRoleResult></AssumeRoleResponse>`), nil
	case "sns." + Region + ".amazonaws.com":
		if r.URL.String() == CertURL {
			return Answer(200, "", string(a.certificate())), nil
		}
		if r.URL.Path == "/" && r.URL.Query().Get("Action") == "ConfirmSubscription" && r.URL.Query().Get("TopicArn") == Topic && r.URL.Query().Get("Token") != "" {
			return Answer(200, "", "<ConfirmSubscriptionResponse/>"), nil
		}
		return Answer(404, "", ""), nil
	}
	return nil, fmt.Errorf("nothing may call %s", r.URL.Host)
}

func (a *AWS) ses(r *http.Request, body []byte) *http.Response {
	const identities = "/v2/email/identities"
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/v2/email/outbound-emails":
		var in struct {
			Content              struct{ Raw struct{ Data []byte } }
			Destination          struct{ ToAddresses, CcAddresses, BccAddresses []string }
			EmailTags            []struct{ Name, Value string }
			ConfigurationSetName string
		}
		if json.Unmarshal(body, &in) != nil || len(in.Content.Raw.Data) == 0 {
			return Error(400, "BadRequestException", "malformed")
		}
		s := Sent{ID: fmt.Sprintf("0102-msg-%d", len(a.sent)+1), Raw: in.Content.Raw.Data, To: in.Destination.ToAddresses, Cc: in.Destination.CcAddresses,
			Bcc: in.Destination.BccAddresses, Tags: map[string]string{}, Set: in.ConfigurationSetName}
		for _, t := range in.EmailTags {
			s.Tags[t.Name] = t.Value
		}
		a.sent = append(a.sent, s)
		return Answer(200, "", `{"MessageId":"`+s.ID+`"}`)
	case r.Method == http.MethodPost && r.URL.Path == identities:
		var in struct{ EmailIdentity string }
		_ = json.Unmarshal(body, &in)
		a.identities[in.EmailIdentity] = map[string]any{"IdentityType": "DOMAIN", "VerificationStatus": "PENDING",
			"DkimAttributes": map[string]any{"Status": "PENDING", "SigningAttributesOrigin": "AWS_SES", "Tokens": []string{"one", "two", "three"}}}
		return Answer(200, "", "{}")
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, identities+"/"):
		name, _ := url.PathUnescape(strings.TrimPrefix(r.URL.Path, identities+"/"))
		is, ok := a.identities[name]
		if !ok {
			return Error(404, "NotFoundException", "no "+name)
		}
		out, _ := json.Marshal(is)
		return Answer(200, "", string(out))
	}
	return Error(404, "NotFoundException", "no such call")
}

func (a *AWS) certificate() []byte {
	t := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "sns.amazonaws.com"}, NotBefore: time.Now().Add(-240 * time.Hour), NotAfter: time.Now().Add(240 * time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, t, t, a.key.Public(), a.key)
	if err != nil {
		panic(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// Message is a message of SNS before it is signed.
type Message map[string]string

// Notification has an event of SES, which is made JSON unless it is a string.
func Notification(id string, at time.Time, event any) Message {
	text, ok := event.(string)
	if !ok {
		raw, err := json.Marshal(event)
		if err != nil {
			panic(err)
		}
		text = string(raw)
	}
	return Message{"Type": "Notification", "MessageId": id, "TopicArn": Topic, "Message": text, "Timestamp": at.UTC().Format("2006-01-02T15:04:05.000Z"), "SignatureVersion": "2", "SigningCertURL": CertURL}
}

// Sign returns the message as SNS sends it.
func (a *AWS) Sign(m Message) []byte {
	var text bytes.Buffer
	for _, field := range []string{"Message", "MessageId", "Subject", "SubscribeURL", "Timestamp", "Token", "TopicArn", "Type"} {
		if v, ok := m[field]; ok {
			text.WriteString(field + "\n" + v + "\n")
		}
	}
	hash, sum := crypto.SHA256, sha256.New()
	if m["SignatureVersion"] == "1" {
		hash, sum = crypto.SHA1, sha1.New() //nolint:gosec // as SNS signs
	}
	_, _ = sum.Write(text.Bytes()) // never fails
	signature, err := rsa.SignPKCS1v15(rand.Reader, a.key, hash, sum.Sum(nil))
	if err != nil {
		panic(err)
	}
	signed := map[string]string{"Signature": base64.StdEncoding.EncodeToString(signature)}
	for k, v := range m {
		signed[k] = v
	}
	out, _ := json.Marshal(signed)
	return out
}
