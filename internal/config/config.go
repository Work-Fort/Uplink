// SPDX-License-Identifier: Apache-2.0

// Package config reads the bootstrap settings: only what the service needs to
// open its database and listeners. Everything else is kept in the database.
package config

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/pflag"
	"github.com/spf13/viper"

	"github.com/Work-Fort/Uplink/internal/domain"
)

const (
	envPrefix   = "UPLINK"
	defaultBind = "127.0.0.1"
	defaultPort = 17600
)

// TLS configures the main listener's certificate. It is plain HTTP without one.
type TLS struct {
	CertFile string
	KeyFile  string
}

// MTLS configures the client-certificate listener. It is off when Addr is "".
type MTLS struct {
	Addr         string
	CertFile     string
	KeyFile      string
	ClientCAFile string
	SANSuffix    string
}

// OIDC configures bearer tokens. They are all refused when Issuer is "".
type OIDC struct {
	Issuer     string
	JWKSURL    string
	Audiences  []string
	CACertFile string
}

// Hive configures where the directories and bundles come from. Without a URL no
// agent, team or bundle has any rights.
type Hive struct {
	URL        string
	CACertFile string
	CertFile   string
	KeyFile    string
	// MaxAge is how long a directory counts as fresh.
	MaxAge time.Duration
}

// S3 configures where messages' files are, at Amazon S3, Cloudflare R2 or
// another service with the same API.
type S3 struct {
	Endpoint   string
	Region     string
	Bucket     string
	AccessKey  string // the names of the secrets
	SecretKey  string
	PathStyle  bool
	CACertFile string
}

// The places where messages' files can be.
const (
	StorageS3 = "s3"
	StorageFS = "fs"
	StorageDB = "db"
)

// Storage configures where messages' files are. Without a backend there are none.
type Storage struct {
	// Backend is StorageS3, StorageFS, StorageDB or "". Load sets it to StorageS3
	// when only an S3 endpoint is given, and to nothing else by itself.
	Backend string
	// Dir has the files of StorageFS.
	Dir string
	// PublicURL is where clients reach Uplink, which serves the files of StorageFS
	// and StorageDB itself. It has no slash at its end.
	PublicURL string
}

// The ceilings that no setting goes beyond.
const (
	maxDirectoryAge = 5 * time.Minute
	maxBodyBytes    = 4 << 20
	minBodyBytes    = 64 << 10
)

// Config is the validated bootstrap configuration.
type Config struct {
	Addr            string
	DB              string
	SecretsDir      string
	MaxBodyBytes    int64
	LogLevel        string
	TLS             TLS
	MTLS            MTLS
	OIDC            OIDC
	Hive            Hive
	Storage         Storage
	S3              S3
	BootstrapAdmins []domain.Caller
	// PrivateMail are the private networks where a connection's mail server may be.
	// Only this setting widens them, and never the API.
	PrivateMail []netip.Prefix
}

// AddFlags declares every setting on flags. Each is also read from the
// environment (--mtls-cert is UPLINK_MTLS_CERT) and the config file.
func AddFlags(flags *pflag.FlagSet) {
	flags.String("config", "", "config file (default <XDG_CONFIG_HOME>/uplink/config.yaml, if it exists)")
	flags.String("bind", defaultBind, "address of the bearer-token listener")
	flags.Int("port", defaultPort, "port of the bearer-token listener")
	flags.String("db", "", "SQLite database file, or postgres:// URL (default <XDG_STATE_HOME>/uplink/uplink.db)")
	flags.String("secrets-dir", "", "directory with a file for each secret, by the name that a credential_ref has; empty: none")
	flags.Int64("max-body-bytes", 1<<20, "largest request body; between 64 KiB and 4 MiB")
	flags.String("tls-cert", "", "server certificate of the bearer-token listener (PEM); empty serves plain HTTP")
	flags.String("tls-key", "", "key of --tls-cert (PEM)")
	flags.String("log-level", "info", "debug, info, warn or error")
	flags.String("mtls-addr", "", "host:port of the client-certificate listener; empty turns it off")
	flags.String("mtls-cert", "", "server certificate of the client-certificate listener (PEM)")
	flags.String("mtls-key", "", "key of --mtls-cert (PEM)")
	flags.String("mtls-client-ca", "", "authorities that client certificates must chain to (PEM)")
	flags.String("mtls-san-suffix", "", "domain of the callers' DNS SANs: agents.example takes <name>.agents.example")
	flags.String("oidc-issuer", "", "exact iss claim of accepted tokens; empty refuses every token")
	flags.String("oidc-jwks-url", "", "URL of the issuer's keys (default: found by OIDC discovery)")
	flags.StringSlice("oidc-audiences", nil, "accepted aud claims; needed with --oidc-issuer")
	flags.String("oidc-ca-cert", "", "more authorities to trust for the issuer's HTTPS (PEM)")
	flags.String("hive-url", "", "base URL of Hive, for its directories and bundles; empty turns it off")
	flags.String("hive-ca-cert", "", "more authorities to trust for Hive's HTTPS (PEM)")
	flags.String("hive-client-cert", "", "client certificate to sign in to Hive with (PEM)")
	flags.String("hive-client-key", "", "key of --hive-client-cert (PEM)")
	flags.Duration("hive-max-age", time.Minute, "how long the directories of Hive count as fresh; at most 5m")
	flags.String("storage-backend", "", "where the files of messages are: s3, fs (a directory) or db (the database) (default s3 with --s3-endpoint, or else no files)")
	flags.String("storage-dir", "", "directory for the files of --storage-backend fs")
	flags.String("storage-public-url", "", "https:// URL where clients reach this Uplink, for the links to files; needed with fs and db")
	flags.String("s3-endpoint", "", "https:// URL of the S3 or R2 API that keeps the files of messages")
	flags.String("s3-region", "", "region of --s3-bucket; R2 has only auto")
	flags.String("s3-bucket", "", "bucket for the files, which nothing else uses")
	flags.String("s3-access-key-ref", "", "name of the secret in --secrets-dir that is the access key ID")
	flags.String("s3-secret-key-ref", "", "name of the secret in --secrets-dir that is the secret access key")
	flags.Bool("s3-path-style", false, "put the bucket in the path of URLs instead of the host name")
	flags.String("s3-ca-cert", "", "more authorities to trust for the endpoint's HTTPS (PEM)")
	flags.StringSlice("allow-private-mail-cidrs", nil, "private networks where IMAP, POP3 and SMTP servers may be, such as 10.1.0.0/16; empty: none")
	flags.StringSlice("bootstrap-admin", nil, "first policy admins, as user:<sub>; read once per database")
}

// Load reads the settings from flags, the environment and the config file, in
// that order of precedence, and validates them.
func Load(flags *pflag.FlagSet) (*Config, error) {
	v := viper.New()
	v.SetEnvPrefix(envPrefix)
	v.SetEnvKeyReplacer(strings.NewReplacer("-", "_"))
	v.AutomaticEnv()
	if err := v.BindPFlags(flags); err != nil {
		return nil, err
	}

	file, explicit := v.GetString("config"), true
	if file == "" {
		explicit = false
		// Without a home directory there is no default file, which is fine.
		if dir, err := xdgDir("XDG_CONFIG_HOME", ".config"); err == nil {
			file = filepath.Join(dir, "config.yaml")
		}
	}
	if file != "" {
		v.SetConfigFile(file)
		if err := v.ReadInConfig(); err != nil && (explicit || !errors.Is(err, os.ErrNotExist)) {
			return nil, fmt.Errorf("read config: %w", err)
		}
	}

	port := v.GetInt("port")
	if port < 1 || port > 65535 {
		return nil, fmt.Errorf("port %q is not between 1 and 65535", v.GetString("port"))
	}
	cfg := &Config{
		Addr:         net.JoinHostPort(v.GetString("bind"), strconv.Itoa(port)),
		DB:           v.GetString("db"),
		SecretsDir:   v.GetString("secrets-dir"),
		MaxBodyBytes: v.GetInt64("max-body-bytes"),
		LogLevel:     v.GetString("log-level"),
		TLS:          TLS{CertFile: v.GetString("tls-cert"), KeyFile: v.GetString("tls-key")},
		MTLS: MTLS{
			Addr:         v.GetString("mtls-addr"),
			CertFile:     v.GetString("mtls-cert"),
			KeyFile:      v.GetString("mtls-key"),
			ClientCAFile: v.GetString("mtls-client-ca"),
			SANSuffix:    strings.Trim(v.GetString("mtls-san-suffix"), "."),
		},
		OIDC: OIDC{
			Issuer:     v.GetString("oidc-issuer"),
			JWKSURL:    v.GetString("oidc-jwks-url"),
			Audiences:  list(v, "oidc-audiences"),
			CACertFile: v.GetString("oidc-ca-cert"),
		},
		Hive: Hive{
			URL:        v.GetString("hive-url"),
			CACertFile: v.GetString("hive-ca-cert"),
			CertFile:   v.GetString("hive-client-cert"),
			KeyFile:    v.GetString("hive-client-key"),
			MaxAge:     v.GetDuration("hive-max-age"),
		},
	}
	cfg.S3 = S3{
		Endpoint:   v.GetString("s3-endpoint"),
		Region:     v.GetString("s3-region"),
		Bucket:     v.GetString("s3-bucket"),
		AccessKey:  v.GetString("s3-access-key-ref"),
		SecretKey:  v.GetString("s3-secret-key-ref"),
		PathStyle:  v.GetBool("s3-path-style"),
		CACertFile: v.GetString("s3-ca-cert"),
	}
	cfg.Storage = Storage{
		Backend:   v.GetString("storage-backend"),
		Dir:       v.GetString("storage-dir"),
		PublicURL: strings.TrimRight(v.GetString("storage-public-url"), "/"),
	}
	if cfg.Storage.Backend == "" && cfg.S3.Endpoint != "" {
		cfg.Storage.Backend = StorageS3
	}
	for _, s := range list(v, "bootstrap-admin") {
		p, ok := domain.ParsePrincipal(s)
		if !ok || p.Kind != domain.KindUser {
			return nil, fmt.Errorf("bootstrap-admin: %q must be user:<sub>", s)
		}
		cfg.BootstrapAdmins = append(cfg.BootstrapAdmins, p)
	}
	for _, s := range list(v, "allow-private-mail-cidrs") {
		p, err := domain.ParsePrivateNetwork("allow-private-mail-cidrs", s)
		if err != nil {
			return nil, err
		}
		cfg.PrivateMail = append(cfg.PrivateMail, p)
	}
	if cfg.DB == "" {
		dir, err := xdgDir("XDG_STATE_HOME", ".local/state")
		if err != nil {
			return nil, fmt.Errorf("no place for the data, set db: %w", err)
		}
		cfg.DB = filepath.Join(dir, "uplink.db")
	}
	return cfg, cfg.validate()
}

func (c *Config) validate() error {
	if (c.TLS.CertFile == "") != (c.TLS.KeyFile == "") {
		return errors.New("tls-cert and tls-key must be set together")
	}
	if c.MaxBodyBytes < minBodyBytes || c.MaxBodyBytes > maxBodyBytes {
		return fmt.Errorf("max-body-bytes must be between %d and %d", minBodyBytes, maxBodyBytes)
	}
	m := c.MTLS
	set := 0
	for _, s := range []string{m.Addr, m.CertFile, m.KeyFile, m.ClientCAFile, m.SANSuffix} {
		if s != "" {
			set++
		}
	}
	if set != 0 && set != 5 {
		return errors.New("mtls-addr, mtls-cert, mtls-key, mtls-client-ca and mtls-san-suffix must be set together")
	}
	h := c.Hive
	if h.MaxAge <= 0 || h.MaxAge > maxDirectoryAge {
		return fmt.Errorf("hive-max-age must be more than 0 and at most %s", maxDirectoryAge)
	}
	if h.URL == "" && h.CACertFile+h.CertFile+h.KeyFile != "" {
		return errors.New("the hive settings need hive-url")
	}
	if (h.CertFile == "") != (h.KeyFile == "") {
		return errors.New("hive-client-cert and hive-client-key must be set together")
	}
	if h.URL != "" {
		if err := CheckURL(h.URL); err != nil {
			return fmt.Errorf("hive-url: %w", err)
		}
	}
	if err := c.S3.validate(); err != nil {
		return err
	}
	if err := c.Storage.validate(c.S3); err != nil {
		return err
	}
	o := c.OIDC
	if o.Issuer == "" {
		if o.JWKSURL != "" || len(o.Audiences) > 0 || o.CACertFile != "" {
			return errors.New("the oidc settings need oidc-issuer")
		}
		return nil
	}
	if len(o.Audiences) == 0 {
		return errors.New("oidc-issuer needs oidc-audiences")
	}
	if err := CheckURL(o.Issuer); err != nil {
		return fmt.Errorf("oidc-issuer: %w", err)
	}
	if o.JWKSURL != "" {
		if err := CheckURL(o.JWKSURL); err != nil {
			return fmt.Errorf("oidc-jwks-url: %w", err)
		}
	}
	return nil
}

func (s S3) validate() error {
	needed := []string{s.Endpoint, s.Region, s.Bucket, s.AccessKey, s.SecretKey}
	if s == (S3{}) {
		return nil
	}
	if slices.Contains(needed, "") {
		return errors.New("s3-endpoint, s3-region, s3-bucket, s3-access-key-ref and s3-secret-key-ref must be set together")
	}
	// Browsers get these URLs, so loopback is no exception.
	if u, err := url.Parse(s.Endpoint); err != nil || u.Scheme != "https" || u.Host == "" {
		return errors.New("s3-endpoint must be an https:// URL")
	}
	return nil
}

// validate refuses settings of a backend that isn't the chosen one, so that nobody
// takes files to be where they are not.
func (s Storage) validate(s3 S3) error {
	switch s.Backend {
	case "", StorageS3:
		if s.Dir != "" || s.PublicURL != "" {
			return errors.New("storage-dir and storage-public-url need storage-backend fs or db")
		}
		if s.Backend == StorageS3 && s3 == (S3{}) {
			return errors.New("storage-backend s3 needs s3-endpoint")
		}
		return nil
	case StorageFS, StorageDB:
	default:
		return fmt.Errorf("storage-backend %q is not s3, fs or db", s.Backend)
	}
	if s3 != (S3{}) {
		return fmt.Errorf("the s3 settings can't be used with storage-backend %s", s.Backend)
	}
	if (s.Dir != "") != (s.Backend == StorageFS) {
		return errors.New("storage-dir must be set with storage-backend fs, and only then")
	}
	// Browsers get these URLs, so loopback is no exception.
	if u, err := url.Parse(s.PublicURL); err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("storage-backend %s needs storage-public-url, an https:// URL without a user or query", s.Backend)
	}
	return nil
}

// CheckURL refuses a URL whose traffic could be read or forged on the way: it
// must be HTTPS, or plain HTTP on this machine itself.
func CheckURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return err
	}
	ip := net.ParseIP(u.Hostname())
	loopback := u.Hostname() == "localhost" || (ip != nil && ip.IsLoopback())
	if u.Host == "" || (u.Scheme != "https" && (u.Scheme != "http" || !loopback)) {
		return fmt.Errorf("%q must be an https:// URL (http:// only on loopback)", raw)
	}
	return nil
}

// list reads a setting that is a list in the file and on the command line, and
// comma-separated in the environment.
func list(v *viper.Viper, key string) []string {
	var out []string
	for _, item := range v.GetStringSlice(key) {
		for s := range strings.SplitSeq(item, ",") {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
	}
	return out
}

func xdgDir(env, fallback string) (string, error) {
	base := os.Getenv(env)
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(home, fallback)
	}
	return filepath.Join(base, "uplink"), nil
}
