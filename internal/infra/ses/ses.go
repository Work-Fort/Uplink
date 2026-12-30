// SPDX-License-Identifier: Apache-2.0

// Package ses is the adapter for Amazon SES: sending and domains with its v2 API,
// and the events that it publishes through Amazon SNS.
package ses

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/credentials/stscreds"
	"github.com/aws/aws-sdk-go-v2/service/sesv2"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"

	"github.com/Work-Fort/Uplink/internal/domain"
)

const (
	// quotaProbe is how soon a used-up quota is tried again. SES counts the last 24
	// hours, so some of it comes back all the time.
	quotaProbe = time.Hour
	// unreachable is for how long to wait when AWS can't be reached at all.
	unreachable = time.Minute
	mostWait    = 24 * time.Hour
)

// Config is for tests. The zero value is AWS itself.
type Config struct {
	Transport http.RoundTripper
	LookupTXT func(ctx context.Context, name string) ([]string, error)
	Now       func() time.Time
}

// Adapter implements every port that SES has something for.
type Adapter struct {
	client    *http.Client
	lookupTXT func(ctx context.Context, name string) ([]string, error)
	now       func() time.Time

	mu    sync.Mutex
	roles map[string]role // by connection
	certs map[string]cert // by URL
}

// role has the temporary keys of a role, so that not every call asks for new ones.
type role struct {
	from [sha256.Size]byte // the credential
	keys aws.CredentialsProvider
}

var (
	_ domain.Submitter            = (*Adapter)(nil)
	_ domain.DeliveryEventHandler = (*Adapter)(nil)
	_ domain.WebhookOptioner      = (*Adapter)(nil)
	_ domain.WebhookConfirmer     = (*Adapter)(nil)
	_ domain.DomainVerifier       = (*Adapter)(nil)
)

// New returns an Adapter. Each call brings its own account: nothing is taken from
// the environment, so no Fort ever uses the keys of the host.
func New(c Config) *Adapter {
	a := &Adapter{lookupTXT: c.LookupTXT, now: c.Now, roles: map[string]role{}, certs: map[string]cert{}, client: &http.Client{
		Transport:     c.Transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	if a.lookupTXT == nil {
		a.lookupTXT = net.DefaultResolver.LookupTXT
	}
	if a.now == nil {
		a.now = time.Now
	}
	return a
}

// Adapter implements domain.EmailProvider.
func (*Adapter) Adapter() domain.AdapterKind { return domain.AdapterSES }

// credential is the secret of a connection, as JSON.
type credential struct {
	Region          string `json:"region"`
	AccessKeyID     string `json:"access_key_id"`
	SecretAccessKey string `json:"secret_access_key"`
	// RoleARN is a role to take with the keys, or "".
	RoleARN    string `json:"role_arn"`
	ExternalID string `json:"external_id"`
	// ConfigurationSet publishes the events of what is sent.
	ConfigurationSet string `json:"configuration_set"`
	// TopicARN is the only SNS topic that events are taken from.
	TopicARN string `json:"sns_topic_arn"`
}

var (
	regionName = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-[0-9]{1,2}$`)
	topicARN   = regexp.MustCompile(`^arn:aws(?:-us-gov)?:sns:([a-z]{2}(?:-[a-z]+)+-[0-9]{1,2}):[0-9]{12}:[A-Za-z0-9_-]{1,256}$`)
	// errCredential never says what is wrong, as it could quote it.
	errCredential = errors.New("the credential of the connection isn't one for Amazon SES")
)

func read(s domain.Secret) (c credential, err error) {
	d := json.NewDecoder(strings.NewReader(s.Reveal()))
	d.DisallowUnknownFields() // a misspelled setting must not be left out silently
	if d.Decode(&c) != nil || !regionName.MatchString(c.Region) || c.AccessKeyID == "" || c.SecretAccessKey == "" ||
		c.TopicARN != "" && !topicARN.MatchString(c.TopicARN) {
		return credential{}, errCredential
	}
	return c, nil
}

// keys returns the keys to call SES with: those of the credential, or the
// temporary ones of its role.
func (a *Adapter) keys(account domain.Account, c credential) aws.CredentialsProvider {
	own := credentials.NewStaticCredentialsProvider(c.AccessKeyID, c.SecretAccessKey, "")
	if c.RoleARN == "" {
		return own
	}
	from := sha256.Sum256([]byte(account.Credential.Reveal()))
	a.mu.Lock()
	defer a.mu.Unlock()
	if known, ok := a.roles[account.ConnectionID]; ok && known.from == from {
		return known.keys
	}
	client := sts.New(sts.Options{Region: c.Region, Credentials: own, HTTPClient: a.client, Retryer: aws.NopRetryer{}})
	keys := aws.NewCredentialsCache(stscreds.NewAssumeRoleProvider(client, c.RoleARN, func(o *stscreds.AssumeRoleOptions) {
		o.RoleSessionName = domain.ServiceName
		if c.ExternalID != "" {
			o.ExternalID = &c.ExternalID
		}
	}))
	a.roles[account.ConnectionID] = role{from, keys}
	return keys
}

// api returns a client for the account. It never repeats a call by itself: SES
// would send a message twice.
func (a *Adapter) api(keys aws.CredentialsProvider, c credential) *sesv2.Client {
	return sesv2.New(sesv2.Options{Region: c.Region, Credentials: keys, HTTPClient: a.client, Retryer: aws.NopRetryer{}})
}

// problem is a refusal. It has the kind of the error and never its message, which
// can quote addresses.
type problem struct {
	status int
	code   string
}

func (e *problem) Error() string { return fmt.Sprintf("amazon answered %d %s", e.status, e.code) }

var errorCode = regexp.MustCompile(`^[A-Za-z]{1,64}$`)

// clean turns an error of the SDK into a problem or a domain.ThrottledError. One
// without an answer from AWS stays what it was, without the URL.
func (a *Adapter) clean(err error) error {
	if err == nil {
		return nil
	}
	var res *awshttp.ResponseError
	if !errors.As(err, &res) || res.HTTPStatusCode() == 0 { // the SDK also wraps failures without an answer
		var u *url.Error
		if errors.As(err, &u) {
			return u.Err
		}
		return err
	}
	p := &problem{status: res.HTTPStatusCode()}
	var api smithy.APIError
	quota := false
	if errors.As(err, &api) {
		if errorCode.MatchString(api.ErrorCode()) {
			p.code = api.ErrorCode()
		}
		// Only the text tells the daily quota from the rate.
		quota = strings.Contains(strings.ToLower(api.ErrorMessage()), "quota")
	}
	now := a.now()
	switch p.code {
	case "TooManyRequestsException", "Throttling", "ThrottlingException", "RequestLimitExceeded":
	case "LimitExceededException":
		quota = true
	case "SendingPausedException":
		return &domain.ThrottledError{Until: now.Add(quotaProbe)} // until somebody resumes it
	default:
		if p.status != http.StatusTooManyRequests {
			return p
		}
	}
	wait := time.Second
	if res.Response != nil {
		if n, err := strconv.Atoi(res.Response.Header.Get("Retry-After")); err == nil && n > 0 {
			wait = time.Duration(min(n, int(mostWait/time.Second))) * time.Second
		}
	}
	if quota {
		wait = max(wait, quotaProbe)
	}
	return &domain.ThrottledError{Until: now.Add(wait), Quota: quota}
}

// get reads a fixed URL of AWS that needs no keys.
func (a *Adapter) get(ctx context.Context, link string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
	if err != nil {
		return nil, errors.New("the link is malformed")
	}
	req.Header.Set("User-Agent", "uplink")
	res, err := a.client.Do(req)
	if err != nil {
		return nil, a.clean(err)
	}
	defer res.Body.Close() //nolint:errcheck // only read
	if res.StatusCode != http.StatusOK {
		return nil, &problem{status: res.StatusCode}
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err == nil && int64(len(data)) > limit {
		err = errors.New("the answer is too long")
	}
	return data, err
}
