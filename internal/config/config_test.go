// SPDX-License-Identifier: Apache-2.0

package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/pflag"
)

func load(t *testing.T, args ...string) (*Config, error) {
	t.Helper()
	flags := pflag.NewFlagSet("test", pflag.ContinueOnError)
	AddFlags(flags)
	if err := flags.Parse(args); err != nil {
		t.Fatal(err)
	}
	return Load(flags)
}

func TestSources(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("XDG_STATE_HOME", dir)
	if err := os.MkdirAll(filepath.Join(dir, "uplink"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "uplink", "config.yaml"), []byte("port: 1000\nbind: 127.0.0.2\nlog-level: warn\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("UPLINK_PORT", "2000")
	t.Setenv("UPLINK_LOG_LEVEL", "error")
	t.Setenv("UPLINK_BOOTSTRAP_ADMIN", "user:a, user:b")
	cfg, err := load(t, "--log-level", "debug")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Addr != "127.0.0.2:2000" || cfg.LogLevel != "debug" || cfg.DB != filepath.Join(dir, "uplink", "uplink.db") ||
		len(cfg.BootstrapAdmins) != 2 || cfg.BootstrapAdmins[1].ID != "b" || cfg.Hive.MaxAge != time.Minute {
		t.Errorf("%+v", cfg)
	}
}

func TestRefusals(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	for want, args := range map[string][]string{
		"port":                             {"--port", "0"},
		"tls-cert and tls-key":             {"--tls-cert", "x"},
		"must be set together":             {"--mtls-addr", ":1"},
		"max-body-bytes":                   {"--max-body-bytes", "99999999"},
		"needs oidc-audiences":             {"--oidc-issuer", "https://id.example"},
		"oidc-issuer: ":                    {"--oidc-issuer", "http://id.example", "--oidc-audiences", "uplink"},
		"need oidc-issuer":                 {"--oidc-audiences", "uplink"},
		"hive-url: ":                       {"--hive-url", "http://hive.example"},
		"need hive-url":                    {"--hive-ca-cert", "x"},
		"hive-max-age":                     {"--hive-max-age", "10m"},
		"bootstrap-admin: \"agent:agt_1\"": {"--bootstrap-admin", "agent:agt_1"},
		"s3-endpoint, s3-region":           {"--s3-endpoint", "https://s3.example"},
		"s3-endpoint must be":              {"--s3-endpoint", "http://127.0.0.1", "--s3-region", "auto", "--s3-bucket", "b", "--s3-access-key-ref", "a", "--s3-secret-key-ref", "s"},
		"read config":                      {"--config", "/none.yaml"},
	} {
		if _, err := load(t, args...); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestS3(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("UPLINK_S3_BUCKET", "mail")
	cfg, err := load(t, "--s3-endpoint", "https://s3.example", "--s3-region", "auto", "--s3-access-key-ref", "s3-id", "--s3-secret-key-ref", "s3-key", "--s3-path-style")
	if want := (S3{Endpoint: "https://s3.example", Region: "auto", Bucket: "mail", AccessKey: "s3-id", SecretKey: "s3-key", PathStyle: true}); err != nil || cfg.S3 != want {
		t.Errorf("%+v, %v", cfg, err)
	}
}
