// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"context"
	"errors"
	"fmt"
	"time"

	uplinkv1 "github.com/Work-Fort/Proto/gen/go/workfort/uplink/v1"
	"github.com/spf13/cobra"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Uplink/internal/client"
)

func domainRevision(ctx context.Context, api *client.Client, args []string) (int64, error) {
	now, err := api.Domain(ctx, args[0])
	return now.GetRevision(), err
}

func domains(c *connection) *cobra.Command {
	return group("domains", "Manage and verify mail domains", listDomains(c),
		asking(c, "get <domain-id>", "Show a domain and its DNS records", 1, func(cmd *cobra.Command, api *client.Client, args []string) (*uplinkv1.Domain, error) {
			return api.Domain(cmd.Context(), args[0])
		}, (*page).domain),
		createDomain(c), updateDomain(c), verifyDomain(c),
		removing(c, "delete <domain-id>", "Delete a domain", "Deleted", domainRevision, func(ctx context.Context, api *client.Client, args []string, revision int64) error {
			return api.DeleteDomain(ctx, args[0], revision)
		}))
}

func (p *page) domain(d *uplinkv1.Domain) {
	out, in := d.GetOutboundVerification(), d.GetInboundVerification()
	envelope := ""
	if in != nil {
		envelope = yes(in.EnvelopeRoutingVerified)
	}
	p.facts("ID", d.Id, "Domain", d.Domain, "Sending provider", d.OutboundConnectionId, "Sending status", word(out.GetStatus()), "Sending checked", when(out.GetLastCheckedAt()),
		"Receiving provider", d.InboundConnectionId, "Receiving status", word(in.GetStatus()), "Receiving checked", when(in.GetLastCheckedAt()), "Envelope check", envelope,
		"Revision", fmt.Sprint(d.Revision), "Created", when(d.CreatedAt), "Updated", when(d.UpdatedAt))
	var rows [][]string
	add := func(direction string, records []*uplinkv1.DnsRecord) {
		for _, r := range records {
			priority := ""
			if r.Priority != nil {
				priority = fmt.Sprint(*r.Priority)
			}
			rows = append(rows, []string{direction, r.Type, r.Name, r.Value, priority, word(r.Status)})
		}
	}
	add("outbound", out.GetRequiredDnsRecords())
	add("inbound", in.GetRequiredDnsRecords())
	if len(rows) > 0 {
		p.line("")
		p.table("", []string{"DNS RECORD FOR", "TYPE", "HOST", "VALUE", "PRIORITY", "STATUS"}, rows)
	}
}

func listDomains(c *connection) *cobra.Command {
	var p paging
	cmd := asking(c, "list", "List domains", 0, func(cmd *cobra.Command, api *client.Client, _ []string) (*uplinkv1.ListDomainsResponse, error) {
		return api.Domains(cmd.Context(), &uplinkv1.ListDomainsRequest{PageSize: p.size, PageToken: p.token})
	}, func(out *page, found *uplinkv1.ListDomainsResponse) {
		var rows [][]string
		for _, d := range found.Domains {
			rows = append(rows, []string{d.Id, d.Domain, word(d.GetOutboundVerification().GetStatus()), word(d.GetInboundVerification().GetStatus())})
		}
		out.table("No domains.", []string{"ID", "DOMAIN", "SENDING", "RECEIVING"}, rows)
		out.next("--page-token", found.NextPageToken)
	})
	p.addFlags(cmd)
	return cmd
}

func createDomain(c *connection) *cobra.Command {
	var in uplinkv1.CreateDomainRequest
	cmd := asking(c, "create", "Add a domain", 0, func(cmd *cobra.Command, api *client.Client, _ []string) (*uplinkv1.Domain, error) {
		return api.CreateDomain(cmd.Context(), &in)
	}, (*page).domain)
	f := cmd.Flags()
	f.StringVar(&in.Domain, "domain", "", "the domain, such as mail.example.com")
	f.StringVar(&in.OutboundConnectionId, "outbound", "", "ID of the provider that sends its mail")
	f.StringVar(&in.InboundConnectionId, "inbound", "", "ID of the provider that receives its mail")
	require(cmd, "domain")
	return cmd
}

func updateDomain(c *connection) *cobra.Command {
	var revision int64
	var outbound, inbound string
	cmd := asking(c, "update <domain-id>", "Change the providers of a domain", 1, func(cmd *cobra.Command, api *client.Client, args []string) (*uplinkv1.Domain, error) {
		if !changed(cmd, "outbound", "inbound") {
			return nil, errNothing
		}
		if err := expect(cmd, &revision, func() (int64, error) { return domainRevision(cmd.Context(), api, args) }); err != nil {
			return nil, err
		}
		return api.UpdateDomain(cmd.Context(), args[0], &uplinkv1.UpdateDomainRequest{ExpectedRevision: revision,
			OutboundConnectionId: given(cmd, "outbound", &outbound), InboundConnectionId: given(cmd, "inbound", &inbound)})
	}, (*page).domain)
	cmd.Long = "Changes what has a flag, and leaves the rest as it is. A direction with another\nprovider has to be verified again."
	cmd.Flags().StringVar(&outbound, "outbound", "", `ID of the provider that sends its mail; "" is none`)
	cmd.Flags().StringVar(&inbound, "inbound", "", `ID of the provider that receives its mail; "" is none`)
	revisionFlag(cmd, &revision)
	return cmd
}

func verifyDomain(c *connection) *cobra.Command {
	var revision int64
	var direction string
	cmd := asking(c, "verify <domain-id>", "Check now if a domain can send or receive", 1, func(cmd *cobra.Command, api *client.Client, args []string) (*uplinkv1.Domain, error) {
		way, err := parse[uplinkv1.MailDirection]("direction", direction)
		if err != nil {
			return nil, err
		}
		if way == nil {
			return nil, errors.New("--direction must be one of " + choices(uplinkv1.MailDirection(0)))
		}
		if err := expect(cmd, &revision, func() (int64, error) { return domainRevision(cmd.Context(), api, args) }); err != nil {
			return nil, err
		}
		return api.VerifyDomain(cmd.Context(), args[0], &uplinkv1.VerifyDomainRequest{Direction: *way, ExpectedRevision: revision})
	}, (*page).domain)
	cmd.Flags().StringVar(&direction, "direction", "", "what to check: "+choices(uplinkv1.MailDirection(0)))
	require(cmd, "direction")
	revisionFlag(cmd, &revision)
	return cmd
}

func senders(c *connection) *cobra.Command {
	return group("senders", "Manage the identities that mailboxes send from", listSenders(c), createSender(c), updateSender(c),
		removing(c, "delete <sender-id>", "Delete a sender", "Deleted", senderRevision, func(ctx context.Context, api *client.Client, args []string, revision int64) error {
			return api.DeleteSender(ctx, args[0], revision)
		}))
}

// findSender returns nil when there is no such sender. mailbox "" is any, for who
// manages them.
func findSender(ctx context.Context, api *client.Client, mailbox, id string) (*uplinkv1.SenderIdentity, error) {
	found, _, err := search(func(token string) ([]*uplinkv1.SenderIdentity, string, error) {
		found, err := api.Senders(ctx, &uplinkv1.ListSenderIdentitiesRequest{MailboxId: mailbox, PageToken: token})
		return found.GetSenderIdentities(), found.GetNextPageToken(), err
	}, func(s *uplinkv1.SenderIdentity) bool { return s.Id == id })
	return found, err
}

func senderRevision(ctx context.Context, api *client.Client, args []string) (int64, error) {
	now, err := findSender(ctx, api, "", args[0])
	if err == nil && now == nil {
		err = fmt.Errorf("no sender has the ID %q", args[0])
	}
	return now.GetRevision(), err
}

func (p *page) sender(s *uplinkv1.SenderIdentity) {
	p.facts("ID", s.Id, "Address", s.Address, "Display name", s.DisplayName, "Reply-To", s.ReplyToAddress, "Mailbox", s.MailboxId, "Domain", s.DomainId,
		"Verified", yes(s.Verified), "Enabled", yes(s.GetEnabled()), "Revision", fmt.Sprint(s.Revision))
}

func listSenders(c *connection) *cobra.Command {
	var p paging
	var mailbox string
	cmd := asking(c, "list", "List senders", 0, func(cmd *cobra.Command, api *client.Client, _ []string) (*uplinkv1.ListSenderIdentitiesResponse, error) {
		return api.Senders(cmd.Context(), &uplinkv1.ListSenderIdentitiesRequest{MailboxId: mailbox, PageSize: p.size, PageToken: p.token})
	}, func(out *page, found *uplinkv1.ListSenderIdentitiesResponse) {
		var rows [][]string
		for _, s := range found.SenderIdentities {
			rows = append(rows, []string{s.Id, s.Address, s.DisplayName, s.MailboxId, yes(s.Verified), yes(s.GetEnabled())})
		}
		out.table("No senders.", []string{"ID", "ADDRESS", "DISPLAY NAME", "MAILBOX", "VERIFIED", "ENABLED"}, rows)
		out.next("--page-token", found.NextPageToken)
	})
	cmd.Flags().StringVar(&mailbox, "mailbox", "", "only those of the mailbox with this ID")
	p.addFlags(cmd)
	return cmd
}

func createSender(c *connection) *cobra.Command {
	var in uplinkv1.CreateSenderIdentityRequest
	cmd := asking(c, "create", "Add a sender", 0, func(cmd *cobra.Command, api *client.Client, _ []string) (*uplinkv1.SenderIdentity, error) {
		return api.CreateSender(cmd.Context(), &in)
	}, (*page).sender)
	f := cmd.Flags()
	f.StringVar(&in.DomainId, "domain", "", "ID of the domain of the address")
	f.StringVar(&in.MailboxId, "mailbox", "", "ID of the mailbox that sends from it")
	f.StringVar(&in.Address, "address", "", "the address, such as team@mail.example.com")
	f.StringVar(&in.DisplayName, "display-name", "", "name that recipients see")
	f.StringVar(&in.ReplyToAddress, "reply-to", "", "where answers go, if not to the address")
	f.BoolVar(&in.Enabled, "enabled", true, "allow its use, or not with --enabled=false")
	require(cmd, "domain", "mailbox", "address")
	return cmd
}

func updateSender(c *connection) *cobra.Command {
	var revision int64
	var name, replyTo string
	var enabled bool
	cmd := asking(c, "update <sender-id>", "Change a sender", 1, func(cmd *cobra.Command, api *client.Client, args []string) (*uplinkv1.SenderIdentity, error) {
		if !changed(cmd, "display-name", "reply-to", "enabled") {
			return nil, errNothing
		}
		if err := expect(cmd, &revision, func() (int64, error) { return senderRevision(cmd.Context(), api, args) }); err != nil {
			return nil, err
		}
		return api.UpdateSender(cmd.Context(), args[0], &uplinkv1.UpdateSenderIdentityRequest{ExpectedRevision: revision, DisplayName: given(cmd, "display-name", &name),
			ReplyToAddress: given(cmd, "reply-to", &replyTo), Enabled: given(cmd, "enabled", &enabled)})
	}, (*page).sender)
	cmd.Long = "Changes what has a flag, and leaves the rest as it is."
	f := cmd.Flags()
	f.StringVar(&name, "display-name", "", `name that recipients see; "" is none`)
	f.StringVar(&replyTo, "reply-to", "", `where answers go; "" is the address itself`)
	f.BoolVar(&enabled, "enabled", true, "allow its use, or not with --enabled=false")
	revisionFlag(cmd, &revision)
	return cmd
}

func suppressions(c *connection) *cobra.Command {
	remove := asking(c, "delete <suppression-id>", "Allow mail to an address again", 1, func(cmd *cobra.Command, api *client.Client, args []string) (*emptypb.Empty, error) {
		return &emptypb.Empty{}, api.DeleteSuppression(cmd.Context(), args[0])
	}, func(p *page, _ *emptypb.Empty) { p.line("Deleted.") })
	return group("suppressions", "Manage the addresses that get no mail", listSuppressions(c), createSuppression(c), remove)
}

func (p *page) suppression(s *uplinkv1.SuppressionEntry) {
	p.facts("ID", s.Id, "Address", s.Address, "Reason", word(s.Reason), "Added", when(s.CreatedAt), "Expires", never(s.ExpiresAt))
}

func never(t *timestamppb.Timestamp) string {
	if t == nil {
		return "never"
	}
	return when(t)
}

func listSuppressions(c *connection) *cobra.Command {
	var p paging
	var address string
	cmd := asking(c, "list", "List suppressed addresses", 0, func(cmd *cobra.Command, api *client.Client, _ []string) (*uplinkv1.ListSuppressionsResponse, error) {
		return api.Suppressions(cmd.Context(), &uplinkv1.ListSuppressionsRequest{Address: address, PageSize: p.size, PageToken: p.token})
	}, func(out *page, found *uplinkv1.ListSuppressionsResponse) {
		var rows [][]string
		for _, s := range found.Suppressions {
			rows = append(rows, []string{s.Id, s.Address, word(s.Reason), when(s.CreatedAt), never(s.ExpiresAt)})
		}
		out.table("No suppressions.", []string{"ID", "ADDRESS", "REASON", "ADDED", "EXPIRES"}, rows)
		out.next("--page-token", found.NextPageToken)
	})
	cmd.Flags().StringVar(&address, "address", "", "only this address")
	p.addFlags(cmd)
	return cmd
}

func createSuppression(c *connection) *cobra.Command {
	var in uplinkv1.CreateSuppressionRequest
	var until string
	cmd := asking(c, "create", "Stop mail to an address", 0, func(cmd *cobra.Command, api *client.Client, _ []string) (*uplinkv1.SuppressionEntry, error) {
		if until != "" {
			t, err := time.Parse(time.RFC3339, until)
			if err != nil {
				return nil, errors.New("--expires-at must be a time such as 2027-01-31T12:00:00Z")
			}
			in.ExpiresAt = timestamppb.New(t)
		}
		return api.CreateSuppression(cmd.Context(), &in)
	}, (*page).suppression)
	cmd.Flags().StringVar(&in.Address, "address", "", "the address")
	cmd.Flags().StringVar(&until, "expires-at", "", "when mail is allowed again, such as 2027-01-31T12:00:00Z (default never)")
	require(cmd, "address")
	return cmd
}
