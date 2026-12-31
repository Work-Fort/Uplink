// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	uplinkv1 "github.com/Work-Fort/Proto/gen/go/workfort/uplink/v1"
	"github.com/spf13/cobra"

	"github.com/Work-Fort/Uplink/internal/client"
)

func mail(c *connection) *cobra.Command {
	return group("mail", "List, read, mark and move the mail of a mailbox", listMail(c), getMail(c), updateMail(c),
		download(c, "download <mailbox-id> <delivery-id> <attachment-id>", "Download an attachment", (*client.Client).DeliveryLink))
}

func (p *page) delivery(d *uplinkv1.Delivery) {
	date := d.ReceivedAt
	if date == nil {
		date = d.SentAt
	}
	p.facts("ID", d.Id, "Folder", word(d.Folder), "Read", yes(d.GetIsRead()), "Starred", yes(d.GetIsStarred()), "Important", yes(d.GetIsImportant()), "Revision", fmt.Sprint(d.Revision),
		"Submission", d.SubmissionId, "Date", when(date), "From", address(d.From), "Reply-To", addressList(d.ReplyTo), "To", addressList(d.To),
		"Cc", addressList(d.Cc), "Bcc", addressList(d.Bcc), "Subject", d.Subject)
	if s := d.AuthSignals; s != nil {
		p.facts("SPF", word(s.Spf), "DKIM", word(s.Dkim), "DMARC", word(s.Dmarc))
	}
	p.text(d.BodyText)
	p.files(d.Attachments)
}

func listMail(c *connection) *cobra.Command {
	var p paging
	var folder, search string
	var important, starred bool
	cmd := &cobra.Command{Use: "list <mailbox-id>", Short: "List or search mail", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		in, err := parse[uplinkv1.DeliveryFolder]("folder", folder)
		if err != nil {
			return err
		}
		api, err := c.open(cmd)
		if err != nil {
			return err
		}
		want := &uplinkv1.ListDeliveriesRequest{Folder: in, Q: search, PageSize: p.size, PageToken: p.token}
		if important {
			want.ImportantOnly = &important
		}
		if starred {
			want.StarredOnly = &starred
		}
		found, err := api.Deliveries(cmd.Context(), args[0], want)
		if err != nil {
			return err
		}
		return c.show(cmd, found, func(out *page) {
			var rows [][]string
			for _, d := range found.Deliveries {
				date, who, marks := d.ReceivedAt, address(d.From), ""
				if d.Direction == uplinkv1.MailDirection_MAIL_DIRECTION_OUTBOUND {
					who = "to " + addressList(d.To)
				}
				if date == nil {
					date = d.SentAt
				}
				if !d.GetIsRead() {
					marks = "new"
				}
				if d.GetIsStarred() {
					marks += " starred"
				}
				if d.GetIsImportant() {
					marks += " important"
				}
				if d.AttachmentCount > 0 {
					marks += fmt.Sprintf(" files:%d", d.AttachmentCount)
				}
				rows = append(rows, []string{d.Id, when(date), word(d.Folder), marks, who, d.Subject})
			}
			out.table("No mail.", []string{"ID", "DATE", "FOLDER", "MARKS", "WHO", "SUBJECT"}, rows)
			out.next("--page-token", found.NextPageToken)
		})
	}}
	cmd.Flags().StringVar(&folder, "folder", "", "only this folder: "+choices(uplinkv1.DeliveryFolder(0))+" (default all but trash)")
	cmd.Flags().StringVar(&search, "query", "", "only mail with these words")
	cmd.Flags().BoolVar(&important, "important", false, "only important mail")
	cmd.Flags().BoolVar(&starred, "starred", false, "only mail with a star")
	p.addFlags(cmd)
	return cmd
}

func getMail(c *connection) *cobra.Command {
	return &cobra.Command{Use: "get <mailbox-id> <delivery-id>", Short: "Read a message", Args: cobra.ExactArgs(2), RunE: func(cmd *cobra.Command, args []string) error {
		api, err := c.open(cmd)
		if err != nil {
			return err
		}
		d, err := api.Delivery(cmd.Context(), args[0], args[1])
		if err != nil {
			return err
		}
		return c.show(cmd, d, func(p *page) { p.delivery(d) })
	}}
}

func updateMail(c *connection) *cobra.Command {
	var revision int64
	var read, unread, star, unstar, important, notImportant bool
	var folder string
	cmd := &cobra.Command{Use: "update <mailbox-id> <delivery-id>", Short: "Mark or move a message", Args: cobra.ExactArgs(2), RunE: func(cmd *cobra.Command, args []string) error {
		to, err := parse[uplinkv1.DeliveryFolder]("folder", folder)
		if err != nil {
			return err
		}
		if !read && !unread && !star && !unstar && !important && !notImportant && to == nil {
			return errNothing
		}
		in := &uplinkv1.UpdateDeliveryRequest{ExpectedRevision: revision, Folder: to}
		if read || unread {
			in.IsRead = &read
		}
		if star || unstar {
			in.IsStarred = &star
		}
		if important || notImportant {
			in.IsImportant = &important
		}
		api, err := c.open(cmd)
		if err != nil {
			return err
		}
		if !cmd.Flags().Changed("revision") {
			now, err := api.Delivery(cmd.Context(), args[0], args[1])
			if err != nil {
				return err
			}
			in.ExpectedRevision = now.Revision
		}
		d, err := api.UpdateDelivery(cmd.Context(), args[0], args[1], in)
		if err != nil {
			return err
		}
		return c.show(cmd, d, func(p *page) {
			p.facts("ID", d.Id, "Folder", word(d.Folder), "Read", yes(d.GetIsRead()), "Starred", yes(d.GetIsStarred()), "Important", yes(d.GetIsImportant()), "Revision", fmt.Sprint(d.Revision))
		})
	}}
	f := cmd.Flags()
	revisionFlag(cmd, &revision)
	f.BoolVar(&read, "read", false, "mark it as read")
	f.BoolVar(&unread, "unread", false, "mark it as not read")
	f.BoolVar(&star, "star", false, "star it")
	f.BoolVar(&unstar, "unstar", false, "take the star away")
	f.BoolVar(&important, "important", false, "mark it as important")
	f.BoolVar(&notImportant, "not-important", false, "mark it as not important")
	f.StringVar(&folder, "folder", "", "move it to inbox, archive or trash, or mail that you sent back to sent")
	cmd.MarkFlagsMutuallyExclusive("read", "unread")
	cmd.MarkFlagsMutuallyExclusive("star", "unstar")
	cmd.MarkFlagsMutuallyExclusive("important", "not-important")
	return cmd
}

// download gets a file by a link, straight from storage.
func download(c *connection, use, short string, link func(api *client.Client, ctx context.Context, mailbox, owner, attachment string) (*uplinkv1.AttachmentDownloadLink, error)) *cobra.Command {
	var out string
	var linkOnly bool
	cmd := &cobra.Command{Use: use, Short: short, Args: cobra.ExactArgs(3), RunE: func(cmd *cobra.Command, args []string) error {
		if out == "" && !linkOnly {
			return fmt.Errorf("add --out <path> or --link-only")
		}
		api, err := c.open(cmd)
		if err != nil {
			return err
		}
		l, err := link(api, cmd.Context(), args[0], args[1], args[2])
		if err != nil {
			return err
		}
		if linkOnly {
			return c.show(cmd, l, func(p *page) { p.line("%s", inLine(l.Url)) })
		}
		if out == "-" {
			return api.Download(cmd.Context(), l, cmd.OutOrStdout())
		}
		if err := save(cmd.Context(), api, l, out); err != nil {
			return err
		}
		// Without the link, which lets anybody who has it download the file.
		file := &uplinkv1.AttachmentRef{Id: args[2], Filename: l.Filename, MediaType: l.MediaType, SizeBytes: l.SizeBytes, Sha256: l.Sha256}
		return c.show(cmd, file, func(p *page) { p.line("Saved %s (%s).", inLine(out), bytesOf(l.SizeBytes)) })
	}}
	cmd.Flags().StringVar(&out, "out", "", "file to write it to, or - for the standard output")
	cmd.Flags().BoolVar(&linkOnly, "link-only", false, "only print a link; whoever has it can download the file until it expires")
	cmd.MarkFlagsMutuallyExclusive("out", "link-only")
	cmd.MarkFlagsOneRequired("out", "link-only")
	return cmd
}

// save writes the file only when all of it is there and right.
func save(ctx context.Context, api *client.Client, l *uplinkv1.AttachmentDownloadLink, name string) error {
	if info, err := os.Stat(name); err == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a file", name)
	}
	f, err := os.CreateTemp(filepath.Dir(name), ".uplink-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) //nolint:errcheck // gone when all went well
	err = api.Download(ctx, l, f)
	if closed := f.Close(); err == nil {
		err = closed
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), name)
}
