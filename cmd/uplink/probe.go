// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/smtp"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Work-Fort/Uplink/internal/domain"
	"github.com/Work-Fort/Uplink/internal/infra/resend"
)

const smtpTimeout = 30 * time.Second

// probeOptions are the settings of a probe. There are no defaults for whose
// account, domain or addresses to use.
type probeOptions struct {
	domain, from, outsider, server, keyFile string
	send                                    bool
	wait                                    time.Duration
}

func probeCommand() *cobra.Command {
	var o probeOptions
	c := &cobra.Command{
		Use:   "probe-resend-envelope",
		Short: "Test whether Resend's receiving API shows the real envelope recipients",
		Long: `Sends test messages to a domain that receives through Resend, and compares what
the receiving API shows with the envelopes that they were sent with. Use a test
account and a test domain. Without --send it only shows what it would do.

It changes nothing in Uplink: mail from Resend stays in quarantine either way.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return probe(cmd.Context(), cmd.OutOrStdout(), o, resend.New(resend.Config{}), smtpSender(o.server))
		},
	}
	f := c.Flags()
	f.StringVar(&o.domain, "domain", "", "test domain that receives through Resend")
	f.StringVar(&o.from, "from", "", "your address to send from")
	f.StringVar(&o.outsider, "outsider", "", "an address in another domain, for headers only; it gets no mail")
	f.StringVar(&o.server, "smtp-server", "", "host:port of the mail server in the domain's MX record")
	f.StringVar(&o.keyFile, "api-key-file", "", "file with a full-access API key of the test account")
	f.BoolVar(&o.send, "send", false, "really send the messages")
	f.DurationVar(&o.wait, "wait", 2*time.Minute, "how long to wait for the messages; at most 10m")
	for _, name := range []string{"domain", "from", "outsider"} {
		_ = c.MarkFlagRequired(name) // they exist
	}
	return c
}

func probe(ctx context.Context, out io.Writer, o probeOptions, adapter *resend.Adapter, send resend.ProbeSender) error {
	messages, err := resend.ProbeMessages(o.domain, o.from, o.outsider)
	if err != nil {
		return err
	}
	var report strings.Builder
	if !o.send {
		for _, m := range messages {
			fmt.Fprintf(&report, "%s: envelope %s\n", m.Case, strings.Join(m.Envelope, ", "))
		}
		report.WriteString("Nothing was sent. Add --send to run the test.\n")
		_, err := io.WriteString(out, report.String())
		return err
	}
	if o.server == "" || o.keyFile == "" {
		return errors.New("--send needs --smtp-server and --api-key-file")
	}
	if o.wait <= 0 || o.wait > 10*time.Minute {
		return errors.New("--wait must be more than 0 and at most 10m")
	}
	raw, err := os.ReadFile(o.keyFile)
	if err != nil {
		return err
	}
	results, err := adapter.Probe(ctx, domain.NewSecret(strings.TrimSpace(string(raw))), o.from, messages, send, o.wait)
	if err != nil {
		return err
	}
	for _, r := range results {
		fmt.Fprintf(&report, "%s: %d received", r.Case, r.Copies)
		for _, f := range resend.ProbeFields() {
			fmt.Fprintf(&report, ", %s %s", f, map[bool]string{true: "exact", false: "wrong"}[r.Exact[f]])
		}
		report.WriteString("\n")
	}
	if exact := resend.Exact(results); len(exact) > 0 {
		fmt.Fprintf(&report, "Exact in every case: %s\n", strings.Join(exact, ", "))
	} else {
		report.WriteString("No field was the envelope in every case.\n")
	}
	_, err = io.WriteString(out, report.String())
	return err
}

// smtpSender talks to a mail server directly, as only that lets the envelope
// differ from the headers.
func smtpSender(server string) resend.ProbeSender {
	return func(ctx context.Context, from string, to []string, data []byte) (err error) {
		ctx, cancel := context.WithTimeout(ctx, smtpTimeout)
		defer cancel()
		conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", server)
		if err != nil {
			return err
		}
		defer conn.Close() //nolint:errcheck // Quit has the result
		deadline, _ := ctx.Deadline()
		if err := conn.SetDeadline(deadline); err != nil {
			return err
		}
		host, _, err := net.SplitHostPort(server)
		if err != nil {
			return err
		}
		c, err := smtp.NewClient(conn, host)
		if err != nil {
			return err
		}
		if ok, _ := c.Extension("STARTTLS"); ok {
			if err := c.StartTLS(&tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}); err != nil {
				return err
			}
		}
		if err := c.Mail(from); err != nil {
			return err
		}
		for _, a := range to {
			if err := c.Rcpt(a); err != nil {
				return err
			}
		}
		w, err := c.Data()
		if err != nil {
			return err
		}
		if _, err := w.Write(data); err != nil {
			return err
		}
		if err := w.Close(); err != nil {
			return err
		}
		return c.Quit()
	}
}
