// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"context"
	"errors"
	"fmt"
	"mime"
	netmail "net/mail"
	"os"
	"path/filepath"

	uplinkv1 "github.com/Work-Fort/Proto/gen/go/workfort/uplink/v1"
	"github.com/google/uuid"
	"github.com/spf13/cobra"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/Work-Fort/Uplink/internal/client"
)

func drafts(c *connection) *cobra.Command {
	return group("drafts", "Write, review and send drafts", listDrafts(c), getDraft(c), createDraft(c), updateDraft(c), deleteDraft(c), attach(c), detach(c),
		download(c, "download <mailbox-id> <draft-id> <attachment-id>", "Download an attachment of a draft", (*client.Client).DraftLink), requestReview(c), submit(c))
}

func (p *page) draft(d *uplinkv1.Draft) {
	html := ""
	if d.GetBodyHtml() != "" {
		html = "yes" // --json has it
	}
	p.facts("ID", d.Id, "Status", word(d.Status), "Revision", fmt.Sprint(d.Revision), "Snapshot", d.SnapshotHash, "Author", actor(d.Author), "Updated", when(d.UpdatedAt),
		"In reply to", d.InReplyToDeliveryId, "Sender", d.SenderIdentityId, "From", address(d.From), "Reply-To", addressList(d.ReplyTo), "To", addressList(d.To),
		"Cc", addressList(d.Cc), "Bcc", addressList(d.Bcc), "Subject", d.Subject, "HTML", html)
	p.text(d.BodyText)
	p.files(d.Attachments)
}

func (c *connection) showDraft(cmd *cobra.Command, d *uplinkv1.Draft) error {
	return c.show(cmd, d, func(p *page) { p.draft(d) })
}

func listDrafts(c *connection) *cobra.Command {
	var p paging
	var status string
	cmd := &cobra.Command{Use: "list <mailbox-id>", Short: "List drafts", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		only, err := parse[uplinkv1.DraftStatus]("status", status)
		if err != nil {
			return err
		}
		api, err := c.open(cmd)
		if err != nil {
			return err
		}
		found, err := api.Drafts(cmd.Context(), args[0], &uplinkv1.ListDraftsRequest{Status: only, PageSize: p.size, PageToken: p.token})
		if err != nil {
			return err
		}
		return c.show(cmd, found, func(out *page) {
			var rows [][]string
			for _, d := range found.Drafts {
				rows = append(rows, []string{d.Id, when(d.UpdatedAt), word(d.Status), actor(d.Author), addressList(d.To), d.Subject})
			}
			out.table("No drafts.", []string{"ID", "UPDATED", "STATUS", "AUTHOR", "TO", "SUBJECT"}, rows)
			out.next("--page-token", found.NextPageToken)
		})
	}}
	cmd.Flags().StringVar(&status, "status", "", "only these: "+choices(uplinkv1.DraftStatus(0)))
	p.addFlags(cmd)
	return cmd
}

func getDraft(c *connection) *cobra.Command {
	return &cobra.Command{Use: "get <mailbox-id> <draft-id>", Short: "Show a draft", Args: cobra.ExactArgs(2), RunE: func(cmd *cobra.Command, args []string) error {
		api, err := c.open(cmd)
		if err != nil {
			return err
		}
		d, err := api.Draft(cmd.Context(), args[0], args[1])
		if err != nil {
			return err
		}
		return c.showDraft(cmd, d)
	}}
}

// content are the flags of what a draft says.
type content struct {
	from, subject, body, bodyFile, html, htmlFile, inReplyTo string
	to, cc, bcc, replyTo                                     []string
}

var contentFlags = []string{"from", "to", "cc", "bcc", "reply-to", "subject", "body", "body-file", "html", "html-file", "in-reply-to"}

func (t *content) addFlags(cmd *cobra.Command) {
	f := cmd.Flags()
	f.StringVar(&t.from, "from", "", "ID of the sender identity to send from")
	f.StringArrayVar(&t.to, "to", nil, `recipients, such as kim@example.org or "Kim <kim@example.org>" (repeatable)`)
	f.StringArrayVar(&t.cc, "cc", nil, "recipients of a copy (repeatable)")
	f.StringArrayVar(&t.bcc, "bcc", nil, "recipients that the others don't see (repeatable)")
	f.StringArrayVar(&t.replyTo, "reply-to", nil, "where answers go, if not to the sender's address (repeatable)")
	f.StringVar(&t.subject, "subject", "", "subject")
	f.StringVar(&t.body, "body", "", "text of the message")
	f.StringVar(&t.bodyFile, "body-file", "", "file with the text of the message, or - for the standard input")
	f.StringVar(&t.html, "html", "", "formatted text of the message, as HTML; without --body, Uplink makes the plain text from it")
	f.StringVar(&t.htmlFile, "html-file", "", "file with the HTML of the message, or - for the standard input")
	f.StringVar(&t.inReplyTo, "in-reply-to", "", "ID of the delivery that this answers")
	cmd.MarkFlagsMutuallyExclusive("body", "body-file")
	cmd.MarkFlagsMutuallyExclusive("html", "html-file")
}

func addresses(flag string, values []string) (out []*uplinkv1.EmailAddress, err error) {
	for _, v := range values {
		if v == "" {
			continue // --cc "" takes them all away
		}
		found, err := netmail.ParseAddressList(v)
		if err != nil {
			return nil, fmt.Errorf("--%s: %q is not an address", flag, v)
		}
		for _, a := range found {
			out = append(out, &uplinkv1.EmailAddress{Address: a.Address, DisplayName: a.Name})
		}
	}
	return out, nil
}

// onto writes what has a flag over in.
func (t *content) onto(cmd *cobra.Command, in *uplinkv1.CreateDraftRequest) error {
	set := cmd.Flags().Changed
	for _, l := range []struct {
		flag   string
		values []string
		to     *[]*uplinkv1.EmailAddress
	}{{"to", t.to, &in.To}, {"cc", t.cc, &in.Cc}, {"bcc", t.bcc, &in.Bcc}, {"reply-to", t.replyTo, &in.ReplyTo}} {
		if set(l.flag) {
			found, err := addresses(l.flag, l.values)
			if err != nil {
				return err
			}
			*l.to = found
		}
	}
	for flag, s := range map[string][2]*string{"from": {&t.from, &in.SenderIdentityId}, "subject": {&t.subject, &in.Subject}, "body": {&t.body, &in.BodyText},
		"in-reply-to": {&t.inReplyTo, &in.InReplyToDeliveryId}} {
		if set(flag) {
			*s[1] = *s[0]
		}
	}
	if set("body-file") {
		text, err := readInput(cmd, "body-file", t.bodyFile)
		if err != nil {
			return err
		}
		in.BodyText = text
	}
	return t.format(cmd, in)
}

// format writes the HTML over in. The text and the HTML say the same, so changing only
// one of them doesn't leave the other as it was.
func (t *content) format(cmd *cobra.Command, in *uplinkv1.CreateDraftRequest) error {
	set := cmd.Flags().Changed
	text, html := set("body") || set("body-file"), t.html
	switch {
	case set("html-file"):
		if t.bodyFile == "-" && t.htmlFile == "-" {
			return errors.New("only one of --body-file and --html-file can be the standard input")
		}
		read, err := readInput(cmd, "html-file", t.htmlFile)
		if err != nil {
			return err
		}
		html = read
	case set("html"):
	case text:
		in.BodyHtml = nil
		return nil
	default:
		return nil
	}
	if in.BodyHtml = nil; html != "" {
		in.BodyHtml = &html
		if !text {
			in.BodyText = ""
		}
	}
	return nil
}

func createDraft(c *connection) *cobra.Command {
	var t content
	cmd := &cobra.Command{Use: "create <mailbox-id>", Short: "Write a draft; this sends nothing", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		in := &uplinkv1.CreateDraftRequest{}
		if err := t.onto(cmd, in); err != nil {
			return err
		}
		api, err := c.open(cmd)
		if err != nil {
			return err
		}
		d, err := api.CreateDraft(cmd.Context(), args[0], in)
		if err != nil {
			return err
		}
		return c.showDraft(cmd, d)
	}}
	t.addFlags(cmd)
	require(cmd, "from")
	return cmd
}

// ownReplyTo is the Reply-To that the draft has itself. Uplink shows that of the
// sender when there is none, which must not stay when the sender changes.
func ownReplyTo(ctx context.Context, api *client.Client, d *uplinkv1.Draft) ([]*uplinkv1.EmailAddress, error) {
	if len(d.ReplyTo) != 1 || d.ReplyTo[0].DisplayName != "" {
		return d.ReplyTo, nil
	}
	from, err := findSender(ctx, api, d.MailboxId, d.SenderIdentityId)
	if err != nil {
		return nil, err
	}
	if from != nil && from.ReplyToAddress == d.ReplyTo[0].Address {
		return nil, nil
	}
	return d.ReplyTo, nil
}

func updateDraft(c *connection) *cobra.Command {
	var t content
	var revision int64
	cmd := &cobra.Command{Use: "update <mailbox-id> <draft-id>", Short: "Change a draft", Long: "Changes what has a flag, and leaves the rest as it is. The text and the HTML of a message belong together: a new --body alone\ntakes the HTML away, and with a new --html alone Uplink makes the text from it.", Args: cobra.ExactArgs(2), RunE: func(cmd *cobra.Command, args []string) error {
		if !changed(cmd, contentFlags...) {
			return errNothing
		}
		api, err := c.open(cmd)
		if err != nil {
			return err
		}
		// Uplink replaces the whole content. Its revision tells if that is newer than
		// what the caller saw.
		now, err := api.Draft(cmd.Context(), args[0], args[1])
		if err != nil {
			return err
		}
		if !cmd.Flags().Changed("revision") {
			revision = now.Revision
		}
		in := &uplinkv1.CreateDraftRequest{SenderIdentityId: now.SenderIdentityId, To: now.To, Cc: now.Cc, Bcc: now.Bcc, Subject: now.Subject, BodyText: now.BodyText, BodyHtml: now.BodyHtml,
			InReplyToDeliveryId: now.InReplyToDeliveryId}
		if !cmd.Flags().Changed("reply-to") {
			if in.ReplyTo, err = ownReplyTo(cmd.Context(), api, now); err != nil {
				return err
			}
		}
		if err := t.onto(cmd, in); err != nil {
			return err
		}
		d, err := api.UpdateDraft(cmd.Context(), args[0], args[1], &uplinkv1.UpdateDraftRequest{ExpectedRevision: revision, SenderIdentityId: in.SenderIdentityId,
			ReplyTo: in.ReplyTo, To: in.To, Cc: in.Cc, Bcc: in.Bcc, Subject: in.Subject, BodyText: in.BodyText, BodyHtml: in.BodyHtml, InReplyToDeliveryId: in.InReplyToDeliveryId})
		if err != nil {
			return err
		}
		return c.showDraft(cmd, d)
	}}
	revisionFlag(cmd, &revision)
	t.addFlags(cmd)
	return cmd
}

// onDraft is a command for one revision of a draft: the one of --revision, or the
// current one.
func onDraft(c *connection, use, short string, args int, run func(cmd *cobra.Command, api *client.Client, args []string, revision int64) error) *cobra.Command {
	var revision int64
	cmd := &cobra.Command{Use: use, Short: short, Args: cobra.ExactArgs(args), RunE: func(cmd *cobra.Command, args []string) error {
		api, err := c.open(cmd)
		if err != nil {
			return err
		}
		if !cmd.Flags().Changed("revision") {
			now, err := api.Draft(cmd.Context(), args[0], args[1])
			if err != nil {
				return err
			}
			revision = now.Revision
		}
		return run(cmd, api, args, revision)
	}}
	revisionFlag(cmd, &revision)
	return cmd
}

func deleteDraft(c *connection) *cobra.Command {
	return onDraft(c, "delete <mailbox-id> <draft-id>", "Delete a draft", 2, func(cmd *cobra.Command, api *client.Client, args []string, revision int64) error {
		if err := api.DeleteDraft(cmd.Context(), args[0], args[1], revision); err != nil {
			return err
		}
		return c.show(cmd, &emptypb.Empty{}, func(p *page) { p.line("Deleted %s.", inLine(args[1])) })
	})
}

func attach(c *connection) *cobra.Command {
	var mediaType string
	cmd := onDraft(c, "attach <mailbox-id> <draft-id> <file-path>", "Add a file to a draft", 3, func(cmd *cobra.Command, api *client.Client, args []string, revision int64) error {
		f, err := os.Open(args[2])
		if err != nil {
			return err
		}
		defer f.Close() //nolint:errcheck // only read
		if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("%s is not a file", args[2])
		}
		kind := mediaType
		if kind == "" { // Uplink takes no parameters, such as a charset
			if kind, _, err = mime.ParseMediaType(mime.TypeByExtension(filepath.Ext(args[2]))); err != nil {
				kind = "application/octet-stream"
			}
		}
		d, err := api.Attach(cmd.Context(), args[0], args[1], revision, filepath.Base(args[2]), kind, f)
		if err != nil {
			return err
		}
		return c.showDraft(cmd, d)
	})
	cmd.Flags().StringVar(&mediaType, "media-type", "", "type of the file, such as application/pdf (default by its name)")
	return cmd
}

func detach(c *connection) *cobra.Command {
	return onDraft(c, "detach <mailbox-id> <draft-id> <attachment-id>", "Take a file off a draft", 3, func(cmd *cobra.Command, api *client.Client, args []string, revision int64) error {
		d, err := api.Detach(cmd.Context(), args[0], args[1], args[2], revision)
		if err != nil {
			return err
		}
		return c.showDraft(cmd, d)
	})
}

// shown is the revision and content of a draft that somebody looked at.
type shown struct {
	revision int64
	hash     string
}

func (s *shown) addFlags(cmd *cobra.Command) {
	revisionFlag(cmd, &s.revision)
	cmd.Flags().StringVar(&s.hash, "snapshot-hash", "", "the snapshot that you looked at; Uplink refuses if the content is another (default the current one)")
}

func (s *shown) fill(cmd *cobra.Command, api *client.Client, args []string) error {
	given := cmd.Flags().Changed
	if given("revision") && given("snapshot-hash") {
		return nil
	}
	now, err := api.Draft(cmd.Context(), args[0], args[1])
	if err != nil {
		return err
	}
	if !given("revision") {
		s.revision = now.Revision
	}
	if !given("snapshot-hash") {
		s.hash = now.SnapshotHash
	}
	return nil
}

func requestReview(c *connection) *cobra.Command {
	var s shown
	cmd := &cobra.Command{Use: "request-review <mailbox-id> <draft-id>", Short: "Ask for a review of a draft", Args: cobra.ExactArgs(2), RunE: func(cmd *cobra.Command, args []string) error {
		api, err := c.open(cmd)
		if err != nil {
			return err
		}
		if err := s.fill(cmd, api, args); err != nil {
			return err
		}
		d, err := api.RequestReview(cmd.Context(), args[0], args[1], &uplinkv1.RequestDraftReviewRequest{ExpectedRevision: s.revision, ExpectedSnapshotHash: s.hash})
		if err != nil {
			return err
		}
		return c.showDraft(cmd, d)
	}}
	s.addFlags(cmd)
	return cmd
}

// unneeded is a flag that commands had to have once. Scripts may still give it.
func unneeded(cmd *cobra.Command, name string) {
	cmd.Flags().Bool(name, false, "not needed any more")
	if err := cmd.Flags().MarkHidden(name); err != nil {
		panic(err) // it was just added
	}
}

func submit(c *connection) *cobra.Command {
	var s shown
	var key, authorization string
	var authorized int64
	cmd := &cobra.Command{Use: "submit <mailbox-id> <draft-id>", Short: "Send a draft", Long: `Sends a draft, which can't be undone. Look at it with "uplink drafts get" first.
An agent sends its own drafts with --authorization, which "uplink sending list" names.`, Args: cobra.ExactArgs(2), RunE: func(cmd *cobra.Command, args []string) error {
		api, err := c.open(cmd)
		if err != nil {
			return err
		}
		if err := s.fill(cmd, api, args); err != nil {
			return err
		}
		if key == "" {
			key = uuid.NewString()
		}
		var sent *uplinkv1.Submission
		same := ""
		if authorization != "" {
			if !cmd.Flags().Changed("authorization-revision") {
				rule, err := api.SendAuthorization(cmd.Context(), args[0], authorization)
				if err != nil {
					return err
				}
				authorized = rule.Revision
			}
			same = fmt.Sprintf(" --authorization-revision %d", authorized)
			sent, err = api.SubmitAuthorized(cmd.Context(), args[0], args[1], &uplinkv1.SubmitAuthorizedDraftRequest{ExpectedRevision: s.revision, ExpectedSnapshotHash: s.hash,
				AuthorizationId: authorization, ExpectedAuthorizationRevision: authorized, IdempotencyKey: key})
		} else {
			sent, err = api.Submit(cmd.Context(), args[0], args[1], &uplinkv1.SubmitDraftRequest{ExpectedRevision: s.revision, ExpectedSnapshotHash: s.hash, Confirm: true, IdempotencyKey: key})
		}
		if client.Unanswered(err) {
			// Only the very same request can't send it twice.
			return fmt.Errorf("%w\nIt is not known if the draft was sent. To try again without sending it twice, add --revision %d --snapshot-hash %s --idempotency-key %s%s",
				err, s.revision, inLine(s.hash), inLine(key), same)
		}
		if err != nil {
			return err
		}
		return c.show(cmd, sent, func(p *page) { p.submission(sent) })
	}}
	s.addFlags(cmd)
	unneeded(cmd, "confirm")
	cmd.Flags().StringVar(&key, "idempotency-key", "", "the same key sends the same draft only once (default a new one)")
	cmd.Flags().StringVar(&authorization, "authorization", "", "for agents: ID of the sending rule to send under")
	cmd.Flags().Int64Var(&authorized, "authorization-revision", 0, "the revision of the rule that you looked at (default the current one)")
	return cmd
}
