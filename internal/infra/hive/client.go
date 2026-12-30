// SPDX-License-Identifier: Apache-2.0

// Package hive follows Hive's directories and shared bundles, by which Uplink
// decides who is in a team and which agents may act.
package hive

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	hivev1 "github.com/Work-Fort/Proto/gen/go/workfort/hive/v1"
	policyv1 "github.com/Work-Fort/Proto/gen/go/workfort/policy/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Uplink/internal/domain"
)

const (
	fetchTimeout  = 10 * time.Second
	maxBody       = 16 << 20
	syncEvery     = 15 * time.Second
	defaultMaxAge = time.Minute
	// Hive can shorten how long bundles last, but not go beyond this.
	bundleMaxAge = 15 * time.Minute
)

// Config says where Hive is and how to sign in to it.
type Config struct {
	URL        string
	CACertFile string // more authorities for Hive's HTTPS
	CertFile   string // client certificate; it needs Hive's team:read
	KeyFile    string
	// MaxAge is how long a directory counts as fresh; 0 is a minute.
	MaxAge time.Duration
}

// source is one of the answers of Hive, with an ETag of its own.
type source struct {
	path    string
	etag    string
	checked time.Time // when Hive last said that it holds; zero when never
}

// Client implements domain.DirectoryReader.
type Client struct {
	url    string
	client *http.Client
	maxAge time.Duration
	now    func() time.Time
	syncs  sync.Mutex // one Sync at a time

	mu                         sync.Mutex
	principals, teams, bundles source
	members                    map[domain.Member]bool
	teamMembers                map[string][]domain.Member
	shared                     *domain.Bundles
}

var _ domain.DirectoryReader = (*Client)(nil)

// New returns a Client that knows nothing yet. The client certificate is read for
// each connection, so that a renewed one is used without a restart.
func New(cfg Config) (*Client, error) {
	conf := &tls.Config{MinVersion: tls.VersionTLS12}
	if cfg.CACertFile != "" {
		pool, err := x509.SystemCertPool()
		if err != nil {
			pool = x509.NewCertPool()
		}
		pem, err := os.ReadFile(cfg.CACertFile)
		if err != nil {
			return nil, fmt.Errorf("read Hive's CA: %w", err)
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("no certificates in %s", cfg.CACertFile)
		}
		conf.RootCAs = pool
	}
	if cfg.CertFile != "" {
		load := func() (*tls.Certificate, error) {
			cert, err := tls.LoadX509KeyPair(cfg.CertFile, cfg.KeyFile)
			return &cert, err
		}
		if _, err := load(); err != nil {
			return nil, fmt.Errorf("load the client certificate for Hive: %w", err)
		}
		conf.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return load() }
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = conf
	transport.IdleConnTimeout = 10 * time.Second // less than between two fetches
	c := &Client{
		now:        time.Now,
		maxAge:     cfg.MaxAge,
		url:        strings.TrimRight(cfg.URL, "/"),
		principals: source{path: "/v1/directory/principals"},
		teams:      source{path: "/v1/directory/teams"},
		bundles:    source{path: "/v1/policy/shared/bundles"},
		client: &http.Client{
			Transport: transport,
			Timeout:   fetchTimeout,
			// Hive doesn't redirect; whoever does must not be believed.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
	if c.maxAge == 0 {
		c.maxAge = defaultMaxAge
	}
	return c, nil
}

// Run follows Hive until ctx ends.
func (c *Client) Run(ctx context.Context) {
	ticker := time.NewTicker(syncEvery)
	defer ticker.Stop()
	for {
		if err := c.Sync(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("hive: could not read everything", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Directory implements domain.DirectoryReader. What is stale is left out, except
// for ordinary bundle grants, which go on until Hive answers again.
func (c *Client) Directory() domain.Directory {
	c.mu.Lock()
	defer c.mu.Unlock()
	fresh := func(s source, maxAge time.Duration) bool {
		age := c.now().Sub(s.checked)
		return !s.checked.IsZero() && age <= maxAge && age >= -maxAge
	}
	out := domain.Directory{Bundles: c.shared}
	if fresh(c.principals, c.maxAge) {
		out.Principals = c.members
	}
	if fresh(c.teams, c.maxAge) {
		out.Teams = c.teamMembers
	}
	out.BundlesFresh = c.shared != nil && fresh(c.bundles, c.shared.MaxAge)
	return out
}

// Sync asks Hive once for each of the three. One that fails doesn't stop the others.
func (c *Client) Sync(ctx context.Context) error {
	c.syncs.Lock()
	defer c.syncs.Unlock()
	return errors.Join(
		fetch(ctx, c, &c.principals, &hivev1.PrincipalDirectory{}, func(d *hivev1.PrincipalDirectory) error {
			c.members = principalsIn(d)
			return nil
		}),
		fetch(ctx, c, &c.teams, &hivev1.TeamDirectory{}, func(d *hivev1.TeamDirectory) error {
			if d.TeamCount != nil && int(d.GetTeamCount()) != len(d.GetTeams()) {
				return errors.New("the number of teams is not the one it says")
			}
			c.teamMembers = teamsIn(d)
			return nil
		}),
		fetch(ctx, c, &c.bundles, &policyv1.ListBundlesResponse{}, func(d *policyv1.ListBundlesResponse) error {
			c.shared = bundlesIn(d)
			return nil
		}),
	)
}

// fetch reads one source, and takes its answer unless it is the one from before.
func fetch[M proto.Message](ctx context.Context, c *Client, s *source, answer M, take func(M) error) (err error) {
	defer func() {
		if err != nil {
			err = fmt.Errorf("%s: %w", s.path, err)
		}
	}()
	c.mu.Lock()
	etag := s.etag
	c.mu.Unlock()
	asked := c.now() // before asking, so that an answer never seems newer than it is
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url+s.path, nil)
	if err != nil {
		return err
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	res, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close() //nolint:errcheck // only read
	unchanged := res.StatusCode == http.StatusNotModified && etag != ""
	if !unchanged {
		if res.StatusCode != http.StatusOK {
			return fmt.Errorf("hive answered %s", res.Status)
		}
		body, err := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
		if err != nil {
			return err
		}
		if len(body) > maxBody {
			return errors.New("the answer is too large")
		}
		if err := wire.Unmarshal(body, answer); err != nil {
			return errors.New("the answer can't be read")
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !unchanged {
		if err := take(answer); err != nil {
			return err
		}
		s.etag = res.Header.Get("ETag")
	}
	s.checked = asked
	return nil
}

func memberOf(kind, id string) (domain.Member, bool) {
	m := domain.Member{Kind: domain.Kind(kind), ID: id}
	return m, id != "" && (m.Kind == domain.KindUser || m.Kind == domain.KindAgent)
}

// principalsIn: only an explicit ACTIVE of an agent lets it act.
func principalsIn(d *hivev1.PrincipalDirectory) map[domain.Member]bool {
	out := map[domain.Member]bool{}
	for _, p := range d.GetPrincipals() {
		m, ok := memberOf(p.GetKind(), p.GetPrincipal())
		if !ok {
			continue
		}
		active := m.Kind == domain.KindAgent && p.GetAgentAccessState() == hivev1.AgentAccessState_AGENT_ACCESS_STATE_ACTIVE
		if before, twice := out[m]; twice {
			active = active && before // entries that disagree deny
		}
		out[m] = active
	}
	return out
}

func teamsIn(d *hivev1.TeamDirectory) map[string][]domain.Member {
	out := map[string][]domain.Member{}
	for _, t := range d.GetTeams() {
		for _, p := range t.GetMembers() {
			if m, ok := memberOf(p.GetKind(), p.GetPrincipal()); ok && t.GetSlug() != "" && !slices.Contains(out[t.GetSlug()], m) {
				out[t.GetSlug()] = append(out[t.GetSlug()], m)
			}
		}
	}
	return out
}

func bundlesIn(d *policyv1.ListBundlesResponse) *domain.Bundles {
	out := &domain.Bundles{Version: d.GetVersion(), MaxAge: bundleMaxAge}
	if d.MaxAge != nil {
		out.MaxAge = min(max(d.GetMaxAge().AsDuration(), 0), bundleMaxAge)
	}
	for _, b := range d.GetBundles() {
		bundle := domain.Bundle{Name: b.GetName(), Privileged: b.GetPrivileged()}
		for _, g := range b.GetGrants() {
			bundle.Grants = append(bundle.Grants, domain.Grant{Permission: g.GetPermission(), Scope: g.GetScope()})
		}
		out.Bundles = append(out.Bundles, bundle)
	}
	for _, a := range d.GetAssignments() {
		out.Assignments = append(out.Assignments, domain.BundleAssignment{ID: a.GetId(), Bundle: a.GetBundle(), Principals: a.GetPrincipals(),
			Scope: a.GetScope(), Description: a.GetDescription()})
	}
	return out
}
