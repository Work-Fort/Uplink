// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/Work-Fort/Uplink/internal/app"
	"github.com/Work-Fort/Uplink/internal/config"
	"github.com/Work-Fort/Uplink/internal/domain"
	"github.com/Work-Fort/Uplink/internal/infra/blobdb"
	"github.com/Work-Fort/Uplink/internal/infra/blobfs"
	"github.com/Work-Fort/Uplink/internal/infra/bloblink"
	"github.com/Work-Fort/Uplink/internal/infra/blobs3"
	"github.com/Work-Fort/Uplink/internal/infra/cfworker"
	"github.com/Work-Fort/Uplink/internal/infra/hive"
	"github.com/Work-Fort/Uplink/internal/infra/httpapi"
	"github.com/Work-Fort/Uplink/internal/infra/imapsmtp"
	"github.com/Work-Fort/Uplink/internal/infra/mailgun"
	"github.com/Work-Fort/Uplink/internal/infra/mailhtml"
	"github.com/Work-Fort/Uplink/internal/infra/mtls"
	"github.com/Work-Fort/Uplink/internal/infra/oidc"
	"github.com/Work-Fort/Uplink/internal/infra/policydoc"
	"github.com/Work-Fort/Uplink/internal/infra/resend"
	"github.com/Work-Fort/Uplink/internal/infra/secretfile"
	"github.com/Work-Fort/Uplink/internal/infra/ses"
	"github.com/Work-Fort/Uplink/internal/infra/sqlstore"
	"github.com/Work-Fort/Uplink/web"
)

const shutdownTimeout = 10 * time.Second

// adapters are the providers of this build, besides the one that needs settings.
var adapters = domain.ProviderRegistry{
	domain.AdapterResend:     resend.New(resend.Config{}),
	domain.AdapterSES:        ses.New(ses.Config{}),
	domain.AdapterCloudflare: cfworker.New(cfworker.Config{}),
	domain.AdapterMailgun:    mailgun.New(mailgun.Config{}),
}

// providers are all adapters. Which private networks a mail server may be in comes
// from the settings alone.
func providers(cfg *config.Config) domain.ProviderRegistry {
	all := domain.ProviderRegistry{domain.AdapterIMAPSMTP: imapsmtp.New(imapsmtp.Config{PrivateNetworks: cfg.PrivateMail})}
	maps.Copy(all, adapters)
	return all
}

// runDaemon serves until ctx ends or a listener fails.
func runDaemon(ctx context.Context, cfg *config.Config) (err error) {
	var level slog.Level
	if err := level.UnmarshalText([]byte(cfg.LogLevel)); err != nil {
		return fmt.Errorf("log-level: %w", err)
	}
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: level})))

	store, err := sqlstore.Open(ctx, cfg.DB)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, store.Close()) }()
	// They close after the background work, which uses them.
	secrets := secretfile.Resolver{Dir: cfg.SecretsDir}
	files, err := openStorage(ctx, cfg, store, secrets)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, files.close()) }()
	key, err := store.PageKey(ctx)
	if err != nil {
		return fmt.Errorf("page token key: %w", err)
	}

	// Background work stops, and is waited for, before the store closes.
	ctx, cancel := context.WithCancel(ctx)
	var background sync.WaitGroup
	defer background.Wait()
	defer cancel()

	var tokens domain.TokenVerifier
	if cfg.OIDC.Issuer != "" {
		verifier, err := oidc.New(oidc.Config{
			Issuer: cfg.OIDC.Issuer, JWKSURL: cfg.OIDC.JWKSURL, Audiences: cfg.OIDC.Audiences,
			CACertFile: cfg.OIDC.CACertFile, CheckURL: config.CheckURL,
		})
		if err != nil {
			return err
		}
		background.Go(func() { verifier.Run(ctx) })
		tokens = verifier
	}
	var directory domain.DirectoryReader
	if cfg.Hive.URL != "" {
		client, err := hive.New(hive.Config{URL: cfg.Hive.URL, CACertFile: cfg.Hive.CACertFile,
			CertFile: cfg.Hive.CertFile, KeyFile: cfg.Hive.KeyFile, MaxAge: cfg.Hive.MaxAge})
		if err != nil {
			return err
		}
		background.Go(func() { client.Run(ctx) })
		directory = client
	}

	codec := policydoc.Codec{}
	auth := app.NewAuthorizer(store, codec, directory)
	pages := app.NewPager(key, time.Now)
	policy := app.NewPolicy(store, codec, store, auth, pages)
	if err := policy.Bootstrap(ctx, cfg.BootstrapAdmins); err != nil {
		return fmt.Errorf("save the first policy: %w", err)
	}
	adapters, objects := providers(cfg), files.objects
	dispatcher := app.NewDispatcher(store, auth, adapters, secrets, objects, mailhtml.Reader{}, time.Now)
	sweeper := app.NewSweeper(store, objects, time.Now)
	inbound := app.NewInbound(app.InboundStores{Mailboxes: store, Deliveries: store, Routes: store, Quarantine: store, Requests: store, Garbage: store},
		auth, objects, mailhtml.Reader{}, pages, time.Now)
	webhooks := app.NewWebhooks(store, store, store, adapters, secrets, inbound, dispatcher, time.Now)
	puller := app.NewPuller(store, adapters, secrets, inbound, time.Now)
	background.Go(func() { dispatcher.Run(ctx) })
	background.Go(func() { puller.Run(ctx) })
	background.Go(func() { webhooks.Run(ctx) })
	background.Go(func() { sweeper.Run(ctx) })
	admin := app.NewAdmin(app.AdminStores{Providers: store, Domains: store, Senders: store, Suppressions: store, Mailboxes: store, Quotas: store, Imports: store},
		auth, adapters, secrets, pages, time.Now)
	api := &httpapi.API{Health: app.NewHealth(store), Tokens: tokens, Admin: admin, Policy: policy, Stopping: ctx.Done(),
		Mail: app.NewMail(app.MailStores{Mailboxes: store, Deliveries: store, Drafts: store, Submissions: store, Garbage: store},
			auth, objects, mailhtml.Reader{}, adapters, pages, time.Now, dispatcher.Wake),
		Sending: app.NewSendAuthorizations(app.SendAuthorizationStores{Mailboxes: store, Authorizations: store}, auth, pages, time.Now),
		Imports: app.NewInboxImports(app.InboxImportStores{Providers: store, Mailboxes: store, Imports: store}, auth, adapters, secrets, pages),
		Inbound: inbound, Webhooks: webhooks,
		Events:  app.NewEvents(store, store, auth, pages),
		Storage: app.NewStorage(store, store, auth, pages, time.Now), Preferences: app.NewPreferences(store),
		Files: files.handler, Version: Version, UI: web.Files(), MaxBody: cfg.MaxBodyBytes}
	servers, err := listeners(cfg, api)
	if err != nil {
		return err
	}
	err = serve(ctx, servers)
	cancel()
	last, done := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer done()
	api.Drain(last)
	return err
}

// storage is where the files of messages are.
type storage struct {
	objects domain.ObjectStore // nil without any
	handler http.Handler       // nil unless Uplink serves the files itself
	close   func() error
}

// openStorage opens the backend that the settings name, and never another one.
func openStorage(ctx context.Context, cfg *config.Config, store *sqlstore.Store, secrets domain.SecretResolver) (storage, error) {
	nothing := func() error { return nil }
	switch cfg.Storage.Backend {
	case "":
		slog.Warn("no storage-backend or s3-endpoint is set, so messages can't have files")
		return storage{close: nothing}, nil
	case config.StorageS3:
		objects, err := bucket(ctx, cfg.S3, secrets)
		if err != nil {
			return storage{}, err
		}
		return storage{objects: objects, close: nothing}, nil
	case config.StorageFS:
		links, err := fileLinks(ctx, cfg.Storage, store)
		if err != nil {
			return storage{}, err
		}
		objects, err := blobfs.New(cfg.Storage.Dir, links)
		if err != nil {
			return storage{}, err
		}
		return storage{objects, objects.Handler(), objects.Close}, nil
	case config.StorageDB:
		links, err := fileLinks(ctx, cfg.Storage, store)
		if err != nil {
			return storage{}, err
		}
		objects := blobdb.New(store, links)
		return storage{objects, objects.Handler(), nothing}, nil
	}
	return storage{}, fmt.Errorf("unknown storage-backend %q", cfg.Storage.Backend)
}

// fileLinks signs links with a key from the database, so that they outlive a
// restart and are good at every Uplink that shares it.
func fileLinks(ctx context.Context, c config.Storage, store *sqlstore.Store) (*bloblink.Links, error) {
	key, err := store.FileLinkKey(ctx)
	if err != nil {
		return nil, fmt.Errorf("file link key: %w", err)
	}
	return bloblink.New(c.PublicURL+httpapi.FilesPath, key, time.Now)
}

func bucket(ctx context.Context, c config.S3, secrets domain.SecretResolver) (*blobs3.Store, error) {
	access, err := secrets.Resolve(ctx, c.AccessKey)
	if err != nil {
		return nil, fmt.Errorf("s3-access-key-ref: %w", err)
	}
	secret, err := secrets.Resolve(ctx, c.SecretKey)
	if err != nil {
		return nil, fmt.Errorf("s3-secret-key-ref: %w", err)
	}
	return blobs3.New(blobs3.Config{Endpoint: c.Endpoint, Region: c.Region, Bucket: c.Bucket, AccessKey: access, SecretKey: secret,
		PathStyle: c.PathStyle, CACertFile: c.CACertFile}, time.Now)
}

func listeners(cfg *config.Config, api *httpapi.API) ([]*http.Server, error) {
	server := api.Server(cfg.Addr, nil)
	servers := []*http.Server{server}
	if cfg.TLS.CertFile != "" {
		conf, err := mtls.ServerConfig(mtls.Files{Cert: cfg.TLS.CertFile, Key: cfg.TLS.KeyFile})
		if err != nil {
			return nil, fmt.Errorf("bearer-token listener: %w", err)
		}
		server.TLSConfig = conf
	}
	if cfg.MTLS.Addr != "" {
		conf, err := mtls.ServerConfig(mtls.Files{Cert: cfg.MTLS.CertFile, Key: cfg.MTLS.KeyFile, ClientCA: cfg.MTLS.ClientCAFile})
		if err != nil {
			return nil, fmt.Errorf("client-certificate listener: %w", err)
		}
		server := api.Server(cfg.MTLS.Addr, mtls.Authenticator(cfg.MTLS.SANSuffix))
		server.TLSConfig = conf
		servers = append(servers, server)
	}
	return servers, nil
}

// serve runs servers until ctx ends or one of them fails, then lets the
// requests under way finish.
func serve(ctx context.Context, servers []*http.Server) error {
	listeners := make([]net.Listener, 0, len(servers))
	for _, s := range servers {
		l, err := net.Listen("tcp", s.Addr)
		if err != nil {
			for _, open := range listeners {
				_ = open.Close()
			}
			return err
		}
		listeners = append(listeners, l)
	}

	failed := make(chan error, len(servers))
	for i, s := range servers {
		slog.Info("listening", "addr", listeners[i].Addr().String(), "tls", s.TLSConfig != nil)
		go func() {
			if s.TLSConfig != nil {
				failed <- s.ServeTLS(listeners[i], "", "")
			} else {
				failed <- s.Serve(listeners[i])
			}
		}()
	}

	var err error
	select {
	case <-ctx.Done():
		slog.Info("shutting down")
	case err = <-failed:
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()
	for _, s := range servers {
		if stop := s.Shutdown(ctx); stop != nil {
			// They had their time.
			slog.Warn("cutting the requests still under way", "err", stop)
			err = errors.Join(err, s.Close())
		}
	}
	return err
}
