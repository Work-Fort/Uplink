// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	uplinkv1 "github.com/Work-Fort/Proto/gen/go/workfort/uplink/v1"
	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"
)

func mailboxes(c *connection) *cobra.Command {
	return group("mailboxes", "List, look at and manage mailboxes", listMailboxes(c), getMailbox(c), mailboxQuota(c), createMailbox(c), updateMailbox(c))
}

func (p *page) mailbox(m *uplinkv1.Mailbox) {
	unread, l := "", m.OutboundLimits
	if l == nil {
		l = &uplinkv1.OutboundLimits{}
	}
	if m.UnreadCount != nil {
		unread = fmt.Sprint(*m.UnreadCount)
	}
	p.facts("ID", m.Id, "Name", m.Name, "Class", word(m.MailboxClass), "Addresses", strings.Join(m.Addresses, ", "), "Agent", m.AssignedAgentId,
		"Sensitive", yes(m.Sensitive), "Unread", unread,
		"Recipients per day", orNone(l.DailyRecipientCap), "Recipients per hour", orNone(l.HourlyRecipientCap),
		"Recipients per message", orNone(l.MaxRecipientsPerMessage),
		"Only to", strings.Join(append(append([]string{}, l.GetAllowedRecipients()...), l.GetAllowedRecipientDomains()...), ", "),
		"Revision", fmt.Sprint(m.Revision), "Created", when(m.CreatedAt), "Updated", when(m.UpdatedAt))
}

func listMailboxes(c *connection) *cobra.Command {
	var p paging
	cmd := &cobra.Command{Use: "list", Short: "List the mailboxes that you may see", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		api, err := c.open(cmd)
		if err != nil {
			return err
		}
		found, err := api.Mailboxes(cmd.Context(), &uplinkv1.ListMailboxesRequest{PageSize: p.size, PageToken: p.token})
		if err != nil {
			return err
		}
		return c.show(cmd, found, func(out *page) {
			var rows [][]string
			for _, m := range found.Mailboxes {
				unread := ""
				if m.UnreadCount != nil {
					unread = fmt.Sprint(*m.UnreadCount)
				}
				rows = append(rows, []string{m.Id, m.Name, word(m.MailboxClass), unread, strings.Join(m.Addresses, ", ")})
			}
			out.table("No mailboxes.", []string{"ID", "NAME", "CLASS", "UNREAD", "ADDRESSES"}, rows)
			out.next("--page-token", found.NextPageToken)
		})
	}}
	p.addFlags(cmd)
	return cmd
}

func getMailbox(c *connection) *cobra.Command {
	return &cobra.Command{Use: "get <mailbox-id>", Short: "Show a mailbox", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		api, err := c.open(cmd)
		if err != nil {
			return err
		}
		m, err := api.Mailbox(cmd.Context(), args[0])
		if err != nil {
			return err
		}
		return c.show(cmd, m, func(p *page) { p.mailbox(m) })
	}}
}

func mailboxQuota(c *connection) *cobra.Command {
	return &cobra.Command{Use: "quota <mailbox-id>", Short: "Show how much a mailbox has sent, and its limits", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		api, err := c.open(cmd)
		if err != nil {
			return err
		}
		q, err := api.MailboxQuota(cmd.Context(), args[0])
		if err != nil {
			return err
		}
		return c.show(cmd, q, func(p *page) {
			p.facts("Mailbox", q.MailboxId, "State", word(q.ThrottleState), "Used today", fmt.Sprint(q.GetDailyUsed()), "Daily limit", orNone(q.DailyCap),
				"Used this hour", fmt.Sprint(q.GetHourlyUsed()), "Hourly limit", orNone(q.HourlyCap), "Try again", when(q.RetryAfter))
		})
	}}
}

// limitFlags are caps: a number, or "none".
type limitFlags struct {
	daily, hourly, message string
	recipients, domains    []string
}

var mailboxLimits = []string{"daily-limit", "hourly-limit", "max-recipients", "allowed-recipient", "allowed-domain"}

func (l *limitFlags) addFlags(cmd *cobra.Command) {
	f := cmd.Flags()
	f.StringVar(&l.daily, "daily-limit", "", "most recipients in a day: a number, or none")
	f.StringVar(&l.hourly, "hourly-limit", "", "most recipients in an hour: a number, or none")
	f.StringVar(&l.message, "max-recipients", "", "most recipients of one message: a number, or none")
	f.StringArrayVar(&l.recipients, "allowed-recipient", nil, `an address that it may send to (repeatable); replaces all, and "" removes them`)
	f.StringArrayVar(&l.domains, "allowed-domain", nil, `a domain that it may send to (repeatable); replaces all, and "" removes them`)
}

func limit[N int32 | int64](flag, s string, bits int, to **N) error {
	switch s {
	case "":
		return nil
	case "none":
		*to = nil
		return nil
	}
	n, err := strconv.ParseInt(s, 10, bits)
	if err != nil || n < 0 {
		return fmt.Errorf("--%s must be a number that isn't negative, or none", flag)
	}
	v := N(n)
	*to = &v
	return nil
}

// onto changes the limits that have a flag.
func (l *limitFlags) onto(m *uplinkv1.OutboundLimits) error {
	if l.recipients != nil {
		m.AllowedRecipients = filled(l.recipients)
	}
	if l.domains != nil {
		m.AllowedRecipientDomains = filled(l.domains)
	}
	return errors.Join(limit("daily-limit", l.daily, 64, &m.DailyRecipientCap), limit("hourly-limit", l.hourly, 64, &m.HourlyRecipientCap),
		limit("max-recipients", l.message, 32, &m.MaxRecipientsPerMessage))
}

// filled is a list without empty values, so that one "" makes it empty.
func filled(values []string) (out []string) {
	for _, v := range values {
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}

func createMailbox(c *connection) *cobra.Command {
	var in uplinkv1.CreateMailboxRequest
	var class string
	var limits limitFlags
	cmd := &cobra.Command{Use: "create", Short: "Make a mailbox", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		k, err := parse[uplinkv1.MailboxClass]("class", class)
		if err != nil {
			return err
		}
		if k == nil {
			return errors.New("--class must be one of " + choices(uplinkv1.MailboxClass(0)))
		}
		in.MailboxClass = *k
		l := &uplinkv1.OutboundLimits{}
		if err := limits.onto(l); err != nil {
			return err
		}
		if proto.Size(l) > 0 {
			in.OutboundLimits = l
		}
		api, err := c.open(cmd)
		if err != nil {
			return err
		}
		m, err := api.CreateMailbox(cmd.Context(), &in)
		if err != nil {
			return err
		}
		return c.show(cmd, m, func(p *page) { p.mailbox(m) })
	}}
	f := cmd.Flags()
	f.StringVar(&in.Name, "name", "", "name of the mailbox")
	f.StringVar(&class, "class", "", "whose it is: "+choices(uplinkv1.MailboxClass(0)))
	f.StringArrayVar(&in.Addresses, "address", nil, "an address that it receives mail for (repeatable)")
	f.StringVar(&in.AssignedAgentId, "assigned-agent", "", "ID of the agent that uses it")
	f.BoolVar(&in.Sensitive, "sensitive", false, "mark it as sensitive")
	limits.addFlags(cmd)
	require(cmd, "name", "class")
	return cmd
}

func updateMailbox(c *connection) *cobra.Command {
	var revision int64
	var name string
	var addresses []string
	var sensitive bool
	var limits limitFlags
	cmd := &cobra.Command{Use: "update <mailbox-id>", Short: "Change a mailbox", Long: "Changes what has a flag, and leaves the rest as it is.", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		if !changed(cmd, append([]string{"name", "address", "sensitive"}, mailboxLimits...)...) {
			return errNothing
		}
		if err := limits.onto(&uplinkv1.OutboundLimits{}); err != nil {
			return err
		}
		api, err := c.open(cmd)
		if err != nil {
			return err
		}
		in := &uplinkv1.UpdateMailboxRequest{ExpectedRevision: revision}
		newLimits := changed(cmd, mailboxLimits...)
		if !cmd.Flags().Changed("revision") || newLimits {
			now, err := api.Mailbox(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			if !cmd.Flags().Changed("revision") {
				in.ExpectedRevision = now.Revision
			}
			if newLimits { // Uplink replaces all of them together
				if in.OutboundLimits = now.OutboundLimits; in.OutboundLimits == nil {
					in.OutboundLimits = &uplinkv1.OutboundLimits{}
				}
				if err := limits.onto(in.OutboundLimits); err != nil {
					return err
				}
			}
		}
		if cmd.Flags().Changed("name") {
			in.Name = &name
		}
		if cmd.Flags().Changed("sensitive") {
			in.Sensitive = &sensitive
		}
		if cmd.Flags().Changed("address") {
			in.Addresses = &uplinkv1.StringListPatch{Values: filled(addresses)}
		}
		m, err := api.UpdateMailbox(cmd.Context(), args[0], in)
		if err != nil {
			return err
		}
		return c.show(cmd, m, func(p *page) { p.mailbox(m) })
	}}
	f := cmd.Flags()
	revisionFlag(cmd, &revision)
	f.StringVar(&name, "name", "", "new name")
	f.StringArrayVar(&addresses, "address", nil, `an address that it receives mail for (repeatable); replaces all, and "" removes them`)
	f.BoolVar(&sensitive, "sensitive", false, "mark it as sensitive, or not with --sensitive=false")
	limits.addFlags(cmd)
	return cmd
}

var errNothing = errors.New("nothing to change: add a flag that says what")

func changed(cmd *cobra.Command, flags ...string) bool {
	for _, f := range flags {
		if cmd.Flags().Changed(f) {
			return true
		}
	}
	return false
}

func require(cmd *cobra.Command, flags ...string) {
	for _, f := range flags {
		_ = cmd.MarkFlagRequired(f) // they exist
	}
}

func revisionFlag(cmd *cobra.Command, to *int64) {
	cmd.Flags().Int64Var(to, "revision", 0, "the revision that you looked at; Uplink refuses if there is a newer one (default the current one)")
}
