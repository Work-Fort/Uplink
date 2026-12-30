// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"errors"
	"fmt"
	"net"
	"strings"

	uplinkv1 "github.com/Work-Fort/Proto/gen/go/workfort/uplink/v1"
	"github.com/spf13/cobra"

	"github.com/Work-Fort/Uplink/internal/client"
)

// What the web UI says before a person agrees. web/src/copy.ts has the same.
const (
	importScope      = "All mail in this inbox — including forwards, aliases, and Bcc messages — goes to this mailbox only. Anyone who can read this mailbox now or later can see imported mail. Importing does not verify domains or grant sending permission."
	importReplaces   = "Replacing an active import with new messages only skips mail not yet imported under the previous setting. Those messages stay untouched at your mail provider."
	importConsent    = "I understand who can read this mailbox and want to import this entire inbox into it"
	importNoReaders  = "No current readers."
	importModeNew    = uplinkv1.InboxImportMode_INBOX_IMPORT_MODE_NEW_ONLY
	importModeChoice = "which messages to import: "
)

func inboxImport(c *connection) *cobra.Command {
	return group("inbox-import", "Import the whole inbox of an IMAP or POP3 provider into a mailbox",
		asking(c, "get <connection-id>", "Show the import of a provider", 1, func(cmd *cobra.Command, api *client.Client, args []string) (*uplinkv1.GetInboxImportResponse, error) {
			return api.InboxImport(cmd.Context(), args[0])
		}, func(p *page, r *uplinkv1.GetInboxImportResponse) {
			if r.Binding == nil {
				p.line("No inbox import.")
				return
			}
			p.binding(r.Binding)
		}), previewImport(c), setImport(c), revokeImport(c))
}

func source(s *uplinkv1.InboxImportSource) string {
	if s == nil {
		return ""
	}
	out := word(s.Protocol) + " " + net.JoinHostPort(s.Host, fmt.Sprint(s.Port)) + " " + s.Username
	if s.Folder != "" {
		out += ", folder " + s.Folder
	}
	return out
}

func mailboxNamed(name, id string) string {
	if name == "" {
		return id
	}
	return name + " (" + id + ")"
}

func (p *page) binding(b *uplinkv1.InboxImportBinding) {
	p.facts("ID", b.Id, "State", word(b.State), "Provider", b.ConnectionId, "Source account", source(b.Source), "Destination mailbox", mailboxNamed(b.MailboxName, b.MailboxId),
		"Messages to import", word(b.ImportMode), "Authorized by", actor(b.AuthorizedBy), "Authorized", when(b.AuthorizedAt),
		"Revoked by", actor(b.RevokedBy), "Revoked", when(b.RevokedAt), "Reason", word(b.RevocationReason), "Revision", fmt.Sprint(b.Revision))
}

// importChoice is what a person decides about an import.
type importChoice struct{ mailbox, mode string }

func (i *importChoice) addFlags(cmd *cobra.Command) {
	cmd.Flags().StringVar(&i.mailbox, "mailbox", "", "ID of the mailbox that gets the mail")
	cmd.Flags().StringVar(&i.mode, "mode", word(importModeNew), importModeChoice+choices(importModeNew))
	require(cmd, "mailbox")
}

func (i *importChoice) request() (*uplinkv1.PreviewInboxImportRequest, error) {
	mode, err := parse[uplinkv1.InboxImportMode]("mode", i.mode)
	if err == nil && mode == nil {
		err = errors.New("--mode must be one of " + choices(importModeNew))
	}
	if err != nil {
		return nil, err
	}
	return &uplinkv1.PreviewInboxImportRequest{MailboxId: i.mailbox, ImportMode: *mode}, nil
}

func previewImport(c *connection) *cobra.Command {
	var choice importChoice
	var readers paging
	cmd := asking(c, "preview <connection-id>", "Show what an import would do; this imports nothing", 1, func(cmd *cobra.Command, api *client.Client, args []string) (*uplinkv1.PreviewInboxImportResponse, error) {
		in, err := choice.request()
		if err != nil {
			return nil, err
		}
		in.ReadersPageSize, in.ReadersPageToken = readers.size, readers.token
		return api.PreviewInboxImport(cmd.Context(), args[0], in)
	}, func(p *page, r *uplinkv1.PreviewInboxImportResponse) {
		p.facts("Source account", source(r.Source), "Destination mailbox", mailboxNamed(r.MailboxName, r.MailboxId), "Class", word(r.MailboxClass),
			"Messages to import", word(r.ImportMode), "Preview token", r.ConsentDigest)
		p.text(importScope)
		if b := r.ExistingBinding; b != nil {
			p.line("")
			p.facts("Importing into", mailboxNamed(b.MailboxName, b.MailboxId))
			if r.ImportMode == importModeNew {
				p.text(importReplaces)
			}
		}
		total := ""
		if r.EffectiveReadersTotal != nil {
			total = fmt.Sprintf(" (%d)", *r.EffectiveReadersTotal)
		}
		p.line("\nWho can read this mailbox%s:", total)
		var rows [][]string
		for _, one := range r.EffectiveReaders {
			rows = append(rows, []string{word(one.Kind), one.Principal, one.DisplayName})
		}
		p.table(importNoReaders, []string{"KIND", "PRINCIPAL", "NAME"}, rows)
		p.next("--page-token", r.NextReadersPageToken)
	})
	choice.addFlags(cmd)
	readers.addFlags(cmd)
	return cmd
}

func setImport(c *connection) *cobra.Command {
	var choice importChoice
	var token string
	var confirm bool
	cmd := asking(c, "set <connection-id>", "Start an import, or replace the one that is there", 1, func(cmd *cobra.Command, api *client.Client, args []string) (*uplinkv1.InboxImportBinding, error) {
		if !confirm {
			return nil, fmt.Errorf("nothing was imported: look at \"uplink inbox-import preview\", then add --confirm-scope to say %q", importConsent)
		}
		in, err := choice.request()
		if err != nil {
			return nil, err
		}
		now, err := api.PreviewInboxImport(cmd.Context(), args[0], in)
		if err != nil {
			return nil, err
		}
		// The digest covers all else, so an older one is refused whatever is new.
		if token == "" {
			token = now.ConsentDigest
		}
		set := &uplinkv1.SetInboxImportRequest{MailboxId: now.MailboxId, ImportMode: now.ImportMode, ExpectedConnectionRevision: now.ConnectionRevision,
			ExpectedMailboxRevision: now.MailboxRevision, ExpectedAccountFingerprint: now.GetSource().GetAccountFingerprint(), ExpectedConsentDigest: token,
			Confirm: true, AcknowledgesWholeInbox: true}
		if now.ExistingBinding != nil {
			set.ExpectedBindingRevision = &now.ExistingBinding.Revision
		}
		return api.SetInboxImport(cmd.Context(), args[0], set)
	}, (*page).binding)
	cmd.Long = strings.Join([]string{"Starts an import.", importScope, `"uplink inbox-import preview" shows who can read the mailbox, and a preview token. With --preview-token
the import only starts if all that the preview showed is still so.`}, "\n\n")
	choice.addFlags(cmd)
	cmd.Flags().StringVar(&token, "preview-token", "", "the preview that you looked at; Uplink refuses if something changed since (default a new one)")
	cmd.Flags().BoolVar(&confirm, "confirm-scope", false, importConsent)
	return cmd
}

func revokeImport(c *connection) *cobra.Command {
	var revision int64
	cmd := asking(c, "revoke <connection-id>", "Stop an import; imported messages stay in the mailbox", 1, func(cmd *cobra.Command, api *client.Client, args []string) (*uplinkv1.InboxImportBinding, error) {
		if err := expect(cmd, &revision, func() (int64, error) {
			now, err := api.InboxImport(cmd.Context(), args[0])
			if err == nil && now.Binding == nil {
				err = errors.New("this provider has no inbox import")
			}
			return now.GetBinding().GetRevision(), err
		}); err != nil {
			return nil, err
		}
		return api.RevokeInboxImport(cmd.Context(), args[0], revision)
	}, (*page).binding)
	revisionFlag(cmd, &revision)
	return cmd
}
