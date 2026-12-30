// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"errors"
	"fmt"
	"strings"

	uplinkv1 "github.com/Work-Fort/Proto/gen/go/workfort/uplink/v1"
	"github.com/spf13/cobra"

	"github.com/Work-Fort/Uplink/internal/client"
)

func sending(c *connection) *cobra.Command {
	return group("sending", "Manage what agents may send without a review", listSending(c),
		asking(c, "get <mailbox-id> <authorization-id>", "Show a sending rule", 2, func(cmd *cobra.Command, api *client.Client, args []string) (*uplinkv1.AgentSendAuthorization, error) {
			return api.SendAuthorization(cmd.Context(), args[0], args[1])
		}, (*page).authorization),
		asking(c, "usage <mailbox-id> <authorization-id>", "Show how much was sent under a rule", 2, func(cmd *cobra.Command, api *client.Client, args []string) (*uplinkv1.AgentSendAuthorizationUsage, error) {
			return api.SendAuthorizationUsage(cmd.Context(), args[0], args[1])
		}, func(p *page, u *uplinkv1.AgentSendAuthorizationUsage) {
			p.facts("ID", u.AuthorizationId, "Sent this hour", fmt.Sprint(u.GetHourlyUsed()), "Sent today", fmt.Sprint(u.GetDailyUsed()), "Try again", when(u.RetryAfter))
		}),
		createSending(c), updateSending(c), revokeSending(c))
}

func (p *page) authorization(a *uplinkv1.AgentSendAuthorization) {
	to, l := a.GetRecipients(), a.GetLimits()
	limits := []string{"", "", ""}
	if l.GetMode() == uplinkv1.AgentSendLimitMode_AGENT_SEND_LIMIT_MODE_LIMITED {
		limits = []string{orNone(l.HourlyRecipientLimit), orNone(l.DailyRecipientLimit), orNone(l.MaxRecipientsPerMessage)}
	}
	p.facts("ID", a.Id, "State", word(a.State), "Mailbox", a.MailboxId, "Agent", a.AgentId, "Sender", a.SenderIdentityId, "Reply-To", a.ReplyToAddress,
		"Recipients", word(to.GetMode()), "Approved addresses", strings.Join(to.GetAllowedAddresses(), ", "), "Sending limits", word(l.GetMode()),
		"Hourly limit", limits[0], "Daily limit", limits[1], "Max per message", limits[2],
		"Authorized by", actor(a.AuthorizedBy), "Revoked by", actor(a.RevokedBy), "Revoked", when(a.RevokedAt),
		"Revision", fmt.Sprint(a.Revision), "Created", when(a.CreatedAt), "Updated", when(a.UpdatedAt))
}

func listSending(c *connection) *cobra.Command {
	var p paging
	var state string
	cmd := asking(c, "list <mailbox-id>", "List the sending rules of a mailbox", 1, func(cmd *cobra.Command, api *client.Client, args []string) (*uplinkv1.ListAgentSendAuthorizationsResponse, error) {
		only, err := parse[uplinkv1.AgentSendAuthorizationState]("state", state)
		if err != nil {
			return nil, err
		}
		return api.SendAuthorizations(cmd.Context(), args[0], &uplinkv1.ListAgentSendAuthorizationsRequest{State: only, PageSize: p.size, PageToken: p.token})
	}, func(out *page, found *uplinkv1.ListAgentSendAuthorizationsResponse) {
		var rows [][]string
		for _, a := range found.Authorizations {
			rows = append(rows, []string{a.Id, word(a.State), a.AgentId, a.SenderIdentityId, word(a.GetRecipients().GetMode()), word(a.GetLimits().GetMode())})
		}
		out.table("No agent sending rules yet. Agents only write drafts by default.", []string{"ID", "STATE", "AGENT", "SENDER", "RECIPIENTS", "LIMITS"}, rows)
		out.next("--page-token", found.NextPageToken)
	})
	cmd.Flags().StringVar(&state, "state", "", "only these: "+choices(uplinkv1.AgentSendAuthorizationState(0)))
	p.addFlags(cmd)
	return cmd
}

// rule are the flags of what an agent may send.
type rule struct {
	recipientMode, limitMode, hourly, daily, message, replyTo string
	recipients                                                []string
}

var ruleFlags = []string{"recipient-mode", "recipient", "limit-mode", "hourly-limit", "daily-limit", "max-per-message", "reply-to"}

func (r *rule) addFlags(cmd *cobra.Command) {
	f := cmd.Flags()
	f.StringVar(&r.recipientMode, "recipient-mode", "", "who the agent may send to: "+choices(uplinkv1.AgentSendRecipientMode(0)))
	f.StringArrayVar(&r.recipients, "recipient", nil, "an approved address, for the allowlist (repeatable); replaces all")
	f.StringVar(&r.limitMode, "limit-mode", "", "if Uplink limits how much it sends: "+choices(uplinkv1.AgentSendLimitMode(0)))
	f.StringVar(&r.hourly, "hourly-limit", "", "most recipients in an hour: a number, or none")
	f.StringVar(&r.daily, "daily-limit", "", "most recipients in a day: a number, or none")
	f.StringVar(&r.message, "max-per-message", "", "most recipients of one message: a number, or none")
	f.StringVar(&r.replyTo, "reply-to", "", "where answers go (default for a new rule: as the sender has it)")
}

// onto writes what has a flag over a rule. A mode takes the details of the other
// mode away.
func (r *rule) onto(cmd *cobra.Command, to *uplinkv1.AgentSendRecipientPolicy, l *uplinkv1.AgentSendLimitPolicy, replyTo *string) error {
	recipientMode, err := parse[uplinkv1.AgentSendRecipientMode]("recipient-mode", r.recipientMode)
	if err != nil {
		return err
	}
	limitMode, err := parse[uplinkv1.AgentSendLimitMode]("limit-mode", r.limitMode)
	if err != nil {
		return err
	}
	if recipientMode != nil {
		if to.Mode = *recipientMode; to.Mode == uplinkv1.AgentSendRecipientMode_AGENT_SEND_RECIPIENT_MODE_ANY {
			to.AllowedAddresses = nil
		}
	}
	if cmd.Flags().Changed("recipient") {
		to.AllowedAddresses = filled(r.recipients)
	}
	if limitMode != nil {
		l.Mode = *limitMode
	}
	if cmd.Flags().Changed("reply-to") {
		*replyTo = r.replyTo
	}
	return errors.Join(limit("hourly-limit", r.hourly, 64, &l.HourlyRecipientLimit), limit("daily-limit", r.daily, 64, &l.DailyRecipientLimit),
		limit("max-per-message", r.message, 32, &l.MaxRecipientsPerMessage))
}

func createSending(c *connection) *cobra.Command {
	var r rule
	var in uplinkv1.CreateAgentSendAuthorizationRequest
	cmd := asking(c, "create <mailbox-id>", "Allow agent sending", 1, func(cmd *cobra.Command, api *client.Client, args []string) (*uplinkv1.AgentSendAuthorization, error) {
		in.Recipients, in.Limits = &uplinkv1.AgentSendRecipientPolicy{}, &uplinkv1.AgentSendLimitPolicy{}
		if err := r.onto(cmd, in.Recipients, in.Limits, &in.ReplyToAddress); err != nil {
			return nil, err
		}
		if in.ReplyToAddress == "" { // as the web UI fills it in
			from, err := findSender(cmd.Context(), api, args[0], in.SenderIdentityId)
			if err != nil {
				return nil, err
			}
			if in.ReplyToAddress = from.GetReplyToAddress(); in.ReplyToAddress == "" {
				in.ReplyToAddress = from.GetAddress()
			}
		}
		return api.CreateSendAuthorization(cmd.Context(), args[0], &in)
	}, (*page).authorization)
	cmd.Long = `Lets the agent of a mailbox send without a review of each message. The rule has no
end date: it applies until "uplink sending revoke".

Unrestricted sending lets this agent email without review or limits. You can revoke
it anytime. For that, use --recipient-mode any --limit-mode unlimited.`
	r.addFlags(cmd)
	cmd.Flags().StringVar(&in.SenderIdentityId, "sender", "", "ID of the sender that it sends from")
	cmd.Flags().StringVar(&in.AgentId, "agent", "", "ID of the agent of the mailbox")
	require(cmd, "sender", "agent", "recipient-mode", "limit-mode")
	return cmd
}

func updateSending(c *connection) *cobra.Command {
	var r rule
	var revision int64
	cmd := asking(c, "update <mailbox-id> <authorization-id>", "Change a sending rule", 2, func(cmd *cobra.Command, api *client.Client, args []string) (*uplinkv1.AgentSendAuthorization, error) {
		if !changed(cmd, ruleFlags...) {
			return nil, errNothing
		}
		// Uplink replaces all but the limits. Its revision tells if the rule is newer
		// than what the caller saw.
		now, err := api.SendAuthorization(cmd.Context(), args[0], args[1])
		if err != nil {
			return nil, err
		}
		if !cmd.Flags().Changed("revision") {
			revision = now.Revision
		}
		in := &uplinkv1.UpdateAgentSendAuthorizationRequest{ExpectedRevision: revision, ReplyToAddress: now.ReplyToAddress, Recipients: now.Recipients,
			Limits:                    &uplinkv1.AgentSendLimitPolicy{Mode: now.GetLimits().GetMode()},
			ClearHourlyRecipientLimit: r.hourly == "none", ClearDailyRecipientLimit: r.daily == "none", ClearMaxRecipientsPerMessage: r.message == "none"}
		if in.Recipients == nil {
			in.Recipients = &uplinkv1.AgentSendRecipientPolicy{}
		}
		if err := r.onto(cmd, in.Recipients, in.Limits, &in.ReplyToAddress); err != nil {
			return nil, err
		}
		if in.Limits.Mode == uplinkv1.AgentSendLimitMode_AGENT_SEND_LIMIT_MODE_UNLIMITED { // which has none to clear
			in.ClearHourlyRecipientLimit, in.ClearDailyRecipientLimit, in.ClearMaxRecipientsPerMessage = false, false, false
		}
		return api.UpdateSendAuthorization(cmd.Context(), args[0], args[1], in)
	}, (*page).authorization)
	cmd.Long = "Changes what has a flag, and leaves the rest as it is. A limit goes away with none,\nand all of them with --limit-mode unlimited."
	r.addFlags(cmd)
	revisionFlag(cmd, &revision)
	return cmd
}

func revokeSending(c *connection) *cobra.Command {
	var revision int64
	cmd := asking(c, "revoke <mailbox-id> <authorization-id>", "Revoke agent sending", 2, func(cmd *cobra.Command, api *client.Client, args []string) (*uplinkv1.AgentSendAuthorization, error) {
		if err := expect(cmd, &revision, func() (int64, error) {
			now, err := api.SendAuthorization(cmd.Context(), args[0], args[1])
			return now.GetRevision(), err
		}); err != nil {
			return nil, err
		}
		return api.RevokeSendAuthorization(cmd.Context(), args[0], args[1], revision)
	}, (*page).authorization)
	cmd.Long = "This agent will return to drafts only, and queued messages under this rule will not send."
	revisionFlag(cmd, &revision)
	return cmd
}
