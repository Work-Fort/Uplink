// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"context"
	"fmt"
	"strings"

	uplinkv1 "github.com/Work-Fort/Proto/gen/go/workfort/uplink/v1"
	"github.com/google/uuid"
	"github.com/spf13/cobra"

	"github.com/Work-Fort/Uplink/internal/client"
)

func quarantine(c *connection) *cobra.Command {
	return group("quarantine", "Manage mail that could not be routed", listQuarantine(c), getQuarantined(c), reprocess(c),
		removing(c, "discard <item-id>", "Delete an item for good", "Discarded", quarantineRevision, func(ctx context.Context, api *client.Client, args []string, revision int64) error {
			return api.Discard(ctx, args[0], revision)
		}))
}

func listQuarantine(c *connection) *cobra.Command {
	var p paging
	cmd := asking(c, "list", "List quarantined items", 0, func(cmd *cobra.Command, api *client.Client, _ []string) (*uplinkv1.ListQuarantinedItemsResponse, error) {
		return api.Quarantined(cmd.Context(), &uplinkv1.ListQuarantinedItemsRequest{PageSize: p.size, PageToken: p.token})
	}, func(out *page, found *uplinkv1.ListQuarantinedItemsResponse) {
		var rows [][]string
		for _, i := range found.Items {
			rows = append(rows, []string{i.Id, when(i.ReceivedAt), word(i.Reason), claimed(i.From), i.Subject, bytesOf(i.SizeBytes), fmt.Sprint(i.ClaimedRecipientsCount), when(i.RetentionExpiresAt), i.ConnectionId})
		}
		out.table("No quarantined items.", []string{"ID", "RECEIVED", "REASON", "FROM", "SUBJECT", "SIZE", "CLAIMED RECIPIENTS", "EXPIRES", "PROVIDER"}, rows)
		out.next("--page-token", found.NextPageToken)
	})
	p.addFlags(cmd)
	return cmd
}

func claimed(l ...*uplinkv1.MailAddress) string {
	var out []*uplinkv1.EmailAddress
	for _, a := range l {
		if a != nil {
			out = append(out, &uplinkv1.EmailAddress{Address: a.Address, DisplayName: a.DisplayName})
		}
	}
	return addressList(out)
}

func getQuarantined(c *connection) *cobra.Command {
	return asking(c, "get <item-id>", "Read a quarantined message", 1, func(cmd *cobra.Command, api *client.Client, args []string) (*uplinkv1.QuarantinedMessage, error) {
		return api.QuarantinedMessage(cmd.Context(), args[0])
	}, func(p *page, m *uplinkv1.QuarantinedMessage) {
		i := m.Item
		p.facts("ID", i.GetId(), "Received", when(i.GetReceivedAt()), "Reason", word(i.GetReason()), "Size", bytesOf(i.GetSizeBytes()), "Expires", when(i.GetRetentionExpiresAt()),
			"Provider", i.GetConnectionId(), "Revision", fmt.Sprint(i.GetRevision()), "From", claimed(i.GetFrom()), "To", claimed(i.GetTo()...), "Cc", claimed(m.Cc...),
			"Claimed recipients", strings.Join(m.ClaimedRecipients, ", "), "Subject", i.GetSubject())
		p.text(m.BodyText)
		p.files(m.Attachments)
	})
}

// search reads the pages of a list until one has what is looked for. Some things
// can only be found that way.
func search[T any](read func(token string) (items []T, next string, err error), is func(T) bool) (found T, ok bool, err error) {
	for token := ""; ; {
		items, next, err := read(token)
		if err != nil {
			return found, false, err
		}
		for _, i := range items {
			if is(i) {
				return i, true, nil
			}
		}
		if next == "" || next == token {
			return found, false, nil
		}
		token = next
	}
}

func quarantineRevision(ctx context.Context, api *client.Client, args []string) (int64, error) {
	item, ok, err := search(func(token string) ([]*uplinkv1.QuarantinedItem, string, error) {
		found, err := api.Quarantined(ctx, &uplinkv1.ListQuarantinedItemsRequest{PageToken: token})
		return found.GetItems(), found.GetNextPageToken(), err
	}, func(i *uplinkv1.QuarantinedItem) bool { return i.Id == args[0] })
	if err == nil && !ok {
		err = fmt.Errorf("no quarantined item has the ID %q", args[0])
	}
	return item.GetRevision(), err
}

func reprocess(c *connection) *cobra.Command {
	var revision int64
	var key, mailbox string
	cmd := asking(c, "reprocess <item-id>", "Try again to route an item, or release it to a mailbox", 1, func(cmd *cobra.Command, api *client.Client, args []string) (*uplinkv1.ReprocessQuarantinedResponse, error) {
		if err := expect(cmd, &revision, func() (int64, error) { return quarantineRevision(cmd.Context(), api, args) }); err != nil {
			return nil, err
		}
		if key == "" {
			key = uuid.NewString()
		}
		out, err := api.Reprocess(cmd.Context(), args[0], &uplinkv1.ReprocessQuarantinedRequest{ExpectedRevision: revision, IdempotencyKey: key, TargetMailboxId: mailbox})
		if client.Unanswered(err) {
			err = fmt.Errorf("%w\nTo try the same request again, add --revision %d --idempotency-key %s", err, revision, inLine(key))
		}
		return out, err
	}, func(p *page, r *uplinkv1.ReprocessQuarantinedResponse) {
		p.facts("ID", r.QuarantineId, "Outcome", word(r.Outcome))
	})
	revisionFlag(cmd, &revision)
	cmd.Flags().StringVar(&mailbox, "mailbox", "", "release it to this mailbox, which you must be able to read")
	cmd.Flags().StringVar(&key, "idempotency-key", "", "the same key repeats the same request (default a new one)")
	return cmd
}
