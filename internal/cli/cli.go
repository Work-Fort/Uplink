// SPDX-License-Identifier: Apache-2.0

// Package cli has the commands with which people and agents use a running Uplink.
package cli

import (
	"context"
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
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Uplink/internal/client"
)

const (
	defaultHost = "127.0.0.1"
	defaultPort = "17600"
	// maxInput is above what Uplink takes in any configuration.
	maxInput = 8 << 20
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
	for _, command := range []func(*connection) *cobra.Command{health, mailboxes, mail, drafts, submissions, events, storage,
		quarantine, providers, inboxImport, domains, senders, suppressions, sending, policy} {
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

// asking is a command that asks Uplink once or more, and shows the answer.
func asking[M proto.Message](c *connection, use, short string, args int, ask func(cmd *cobra.Command, api *client.Client, args []string) (M, error), human func(*page, M)) *cobra.Command {
	return &cobra.Command{Use: use, Short: short, Args: cobra.ExactArgs(args), RunE: func(cmd *cobra.Command, args []string) error {
		api, err := c.open(cmd)
		if err != nil {
			return err
		}
		m, err := ask(cmd, api, args)
		if err != nil {
			return err
		}
		return c.show(cmd, m, func(p *page) { human(p, m) })
	}}
}

// removing is a command that ends something, whose ID is the last argument.
// current reads its revision.
func removing(c *connection, use, short, done string, current func(ctx context.Context, api *client.Client, args []string) (int64, error),
	remove func(ctx context.Context, api *client.Client, args []string, revision int64) error) *cobra.Command {
	var revision int64
	args := strings.Count(use, "<")
	cmd := asking(c, use, short, args, func(cmd *cobra.Command, api *client.Client, args []string) (*emptypb.Empty, error) {
		err := expect(cmd, &revision, func() (int64, error) { return current(cmd.Context(), api, args) })
		if err == nil {
			err = remove(cmd.Context(), api, args, revision)
		}
		return &emptypb.Empty{}, err
	}, func(p *page, _ *emptypb.Empty) { p.line("%s.", done) })
	revisionFlag(cmd, &revision)
	return cmd
}

// expect sets the revision to the current one, unless --revision names it.
func expect(cmd *cobra.Command, revision *int64, current func() (int64, error)) (err error) {
	if !cmd.Flags().Changed("revision") {
		*revision, err = current()
	}
	return err
}

// readInput reads the file of a flag, or the standard input for "-".
func readInput(cmd *cobra.Command, flag, name string) (string, error) {
	from := cmd.InOrStdin()
	if name != "-" {
		f, err := os.Open(name)
		if err != nil {
			return "", err
		}
		defer f.Close() //nolint:errcheck // only read
		from = f
	}
	raw, err := io.ReadAll(io.LimitReader(from, maxInput+1))
	if err != nil {
		return "", fmt.Errorf("--%s: %w", flag, err)
	}
	if len(raw) > maxInput {
		return "", fmt.Errorf("--%s: the text is too long", flag)
	}
	return string(raw), nil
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
