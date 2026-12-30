// SPDX-License-Identifier: Apache-2.0

// Package cli has the commands with which people and agents use a running Uplink.
package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Uplink/internal/client"
)

const (
	defaultHost = "127.0.0.1"
	defaultPort = "17600"
)

// connection is how the commands reach Uplink and answer.
type connection struct {
	url, host, port                   string
	caCert, clientCert, clientKey     string
	storageCACert                     string
	tokenFile, credentialsFile, token string
	json                              bool
}

// settings are the flags that also are environment variables.
func (c *connection) settings() []setting {
	return []setting{
		{&c.url, "url", "UPLINK_URL", "", "base URL of Uplink; overrides --host and --port"},
		{&c.host, "host", "UPLINK_BIND", defaultHost, "host of Uplink"},
		{&c.port, "port", "UPLINK_PORT", defaultPort, "port of Uplink"},
		{&c.caCert, "ca-cert", "UPLINK_CA_CERT", "", "authorities to trust for Uplink's HTTPS, instead of the system's (PEM)"},
		{&c.clientCert, "client-cert", "UPLINK_CLIENT_CERT", "", "client certificate to sign in with (PEM)"},
		{&c.clientKey, "client-key", "UPLINK_CLIENT_KEY", "", "key of --client-cert (PEM)"},
		{&c.tokenFile, "token-file", "UPLINK_TOKEN_FILE", "", "file with a bearer token to sign in with"},
		{&c.credentialsFile, "credentials-file", "UPLINK_CREDENTIALS_FILE", "", `file with a bearer token, or with JSON such as {"token":"..."}`},
		{&c.storageCACert, "storage-ca-cert", "UPLINK_STORAGE_CA_CERT", "", "more authorities to trust for the storage of attachments (PEM)"},
	}
}

type setting struct {
	to                       *string
	flag, env, preset, usage string
}

func (c *connection) addFlags(cmd *cobra.Command) {
	f := cmd.PersistentFlags()
	for _, s := range c.settings() {
		f.StringVar(s.to, s.flag, s.preset, s.usage+" (env: "+s.env+")")
	}
	f.BoolVar(&c.json, "json", false, "print the answer as ProtoJSON")
}

// Commands returns the client commands.
func Commands() []*cobra.Command {
	// Each has its own flags, so that the daemon doesn't get them.
	var out []*cobra.Command
	for _, command := range []func(*connection) *cobra.Command{health, mailboxes, mail, drafts, submissions, events, storage} {
		c := &connection{}
		cmd := command(c)
		c.addFlags(cmd)
		out = append(out, cmd)
	}
	return out
}

// group is a command that only has others, and refuses those that it doesn't have.
func group(use, short string, commands ...*cobra.Command) *cobra.Command {
	cmd := &cobra.Command{Use: use, Short: short, Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() }}
	cmd.AddCommand(commands...)
	return cmd
}

// open reads the settings and returns a client.
func (c *connection) open(cmd *cobra.Command) (*client.Client, error) {
	flags := cmd.Flags()
	for _, s := range c.settings() {
		if v := os.Getenv(s.env); v != "" && !flags.Changed(s.flag) {
			*s.to = v
		}
	}
	base := c.url
	if base == "" {
		if n, err := strconv.ParseUint(c.port, 10, 16); err != nil || n == 0 {
			return nil, errors.New("--port must be between 1 and 65535")
		}
		scheme := "http"
		if c.caCert != "" || c.clientCert != "" {
			scheme = "https"
		}
		base = scheme + "://" + net.JoinHostPort(c.host, c.port)
	}
	// A flag counts before the environment.
	file := c.tokenFile
	if file == "" || flags.Changed("credentials-file") && !flags.Changed("token-file") {
		file = c.credentialsFile
	}
	if file != "" {
		var err error
		if c.token, err = readToken(file); err != nil {
			return nil, err
		}
	}
	out, err := client.New(client.Config{URL: base, Token: c.token, CACertFile: c.caCert, CertFile: c.clientCert, KeyFile: c.clientKey, StorageCACertFile: c.storageCACert})
	if err == nil && c.token != "" && inTheOpen(base) {
		_, err = fmt.Fprintln(cmd.ErrOrStderr(), "Warning: this connection is plain HTTP, so others on the network could read your token and mail. Use an https:// URL if you can.")
	}
	return out, err
}

// inTheOpen reports whether a URL that client.New takes goes unencrypted to
// another computer.
func inTheOpen(base string) bool {
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "http" || u.Hostname() == "localhost" {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	return ip == nil || !ip.IsLoopback()
}

// readToken reads a token, by itself or in JSON. Errors don't quote the file.
func readToken(name string) (string, error) {
	raw, err := os.ReadFile(name)
	if err != nil {
		return "", err
	}
	token := strings.TrimSpace(string(raw))
	if strings.HasPrefix(token, "{") {
		var in struct {
			Token string `json:"token"`
		}
		if json.Unmarshal(raw, &in) != nil {
			return "", fmt.Errorf("%s is not valid JSON", name)
		}
		token = strings.TrimSpace(in.Token)
	}
	if token == "" {
		return "", fmt.Errorf("%s has no token", name)
	}
	if strings.ContainsFunc(token, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return "", fmt.Errorf("%s has something else than one token", name)
	}
	return token, nil
}

// show prints an answer: as ProtoJSON, or as human writes it.
func (c *connection) show(cmd *cobra.Command, m proto.Message, human func(*page)) error {
	if c.json {
		raw, err := wire.Marshal(m)
		if err != nil {
			return err
		}
		_, err = cmd.OutOrStdout().Write(append(raw, '\n'))
		return err
	}
	p := &page{}
	human(p)
	_, err := io.WriteString(cmd.OutOrStdout(), p.String())
	return err
}

// paging are the flags of a list.
type paging struct {
	size  int32
	token string
}

func (p *paging) addFlags(cmd *cobra.Command) {
	cmd.Flags().Int32Var(&p.size, "page-size", 0, "how many to list at most; 0 leaves it to Uplink")
	cmd.Flags().StringVar(&p.token, "page-token", "", "where to go on, from the page before")
}
