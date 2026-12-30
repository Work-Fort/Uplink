// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"context"
	"errors"
	"fmt"
	"time"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	uplinkv1 "github.com/Work-Fort/Proto/gen/go/workfort/uplink/v1"
	"github.com/spf13/cobra"
	"google.golang.org/protobuf/types/known/emptypb"
)

func health(c *connection) *cobra.Command {
	return &cobra.Command{Use: "health", Short: "Check that Uplink works", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		api, err := c.open(cmd)
		if err != nil {
			return err
		}
		if err := api.Health(cmd.Context()); err != nil {
			return err
		}
		return c.show(cmd, &emptypb.Empty{}, func(p *page) { p.line("Uplink is healthy.") })
	}}
}

func submissions(c *connection) *cobra.Command {
	return group("submissions", "See what became of mail that was sent", listSubmissions(c), getSubmission(c))
}

func (p *page) submission(s *uplinkv1.Submission) {
	p.facts("ID", s.Id, "State", word(s.State), "Reason", word(s.FailureReason), "Try again", when(s.RetryAfter), "Draft", s.DraftId, "Delivery", s.DeliveryId,
		"Submitted by", actor(s.SubmittedBy), "Approved by", actor(s.ApprovedBy), "Created", when(s.CreatedAt), "Updated", when(s.UpdatedAt))
	var rows [][]string
	for _, r := range s.Recipients {
		rows = append(rows, []string{r.Address, word(r.HeaderKind), word(r.State), word(r.FailureReason)})
	}
	if len(rows) > 0 {
		p.line("")
		p.table("", []string{"RECIPIENT", "AS", "STATE", "REASON"}, rows)
	}
}

func listSubmissions(c *connection) *cobra.Command {
	var p paging
	var state string
	cmd := &cobra.Command{Use: "list <mailbox-id>", Short: "List submissions", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		only, err := parse[uplinkv1.SubmissionState]("state", state)
		if err != nil {
			return err
		}
		api, err := c.open(cmd)
		if err != nil {
			return err
		}
		found, err := api.Submissions(cmd.Context(), args[0], &uplinkv1.ListSubmissionsRequest{State: only, PageSize: p.size, PageToken: p.token})
		if err != nil {
			return err
		}
		return c.show(cmd, found, func(out *page) {
			var rows [][]string
			for _, s := range found.Submissions {
				rows = append(rows, []string{s.Id, when(s.CreatedAt), word(s.State), fmt.Sprint(s.RecipientCount), s.DraftId, word(s.FailureReason)})
			}
			out.table("No submissions.", []string{"ID", "CREATED", "STATE", "RECIPIENTS", "DRAFT", "REASON"}, rows)
			out.next("--page-token", found.NextPageToken)
		})
	}}
	cmd.Flags().StringVar(&state, "state", "", "only these: "+choices(uplinkv1.SubmissionState(0)))
	p.addFlags(cmd)
	return cmd
}

func getSubmission(c *connection) *cobra.Command {
	return &cobra.Command{Use: "get <mailbox-id> <submission-id>", Short: "Show a submission and each recipient", Args: cobra.ExactArgs(2), RunE: func(cmd *cobra.Command, args []string) error {
		api, err := c.open(cmd)
		if err != nil {
			return err
		}
		s, err := api.Submission(cmd.Context(), args[0], args[1])
		if err != nil {
			return err
		}
		return c.show(cmd, s, func(p *page) { p.submission(s) })
	}}
}

func events(c *connection) *cobra.Command {
	return group("events", "See what happens in a mailbox", listEvents(c), watchEvents(c))
}

func eventRow(e *uplinkv1.MailboxEvent) []string {
	return []string{when(e.OccurredAt), word(e.Kind), e.ResourceId, fmt.Sprint(e.Revision), e.EventId}
}

func listEvents(c *connection) *cobra.Command {
	var in uplinkv1.ListMailboxEventsRequest
	cmd := &cobra.Command{Use: "list", Short: "List events, the oldest first", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		api, err := c.open(cmd)
		if err != nil {
			return err
		}
		found, err := api.Events(cmd.Context(), &in)
		if err != nil {
			return err
		}
		return c.show(cmd, found, func(p *page) {
			var rows [][]string
			for _, e := range found.Events {
				rows = append(rows, eventRow(e))
			}
			p.table("No events.", []string{"TIME", "EVENT", "RESOURCE", "REVISION", "CURSOR"}, rows)
			if found.NextCursor != "" {
				p.line("\nLater events: add --after %s", inLine(found.NextCursor))
			}
		})
	}}
	f := cmd.Flags()
	f.StringVar(&in.MailboxId, "mailbox", "", "ID of the mailbox")
	f.StringVar(&in.AfterCursor, "after", "", "only events after this cursor")
	f.Int32Var(&in.Limit, "limit", 0, "how many to list at most; 0 leaves it to Uplink")
	require(cmd, "mailbox")
	return cmd
}

// errSeen ends a watch that wants one event.
var errSeen = errors.New("seen")

func watchEvents(c *connection) *cobra.Command {
	var in uplinkv1.StreamMailboxEventsRequest
	var once bool
	var timeout time.Duration
	cmd := &cobra.Command{Use: "watch", Short: "Print events as they happen", Long: `Prints each event on a line of its own as it happens. Without --after that is from
now on. To go on after an interruption, give --after the cursor of the last event.`, Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		if timeout < 0 {
			return errors.New("--timeout can't be negative")
		}
		api, err := c.open(cmd)
		if err != nil {
			return err
		}
		ctx := cmd.Context()
		if timeout > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, timeout)
			defer cancel()
		}
		err = api.Watch(ctx, &in, func(e *uplinkv1.MailboxEvent) error {
			in.AfterCursor = e.EventId
			err := c.show(cmd, e, func(p *page) {
				row := eventRow(e)
				p.line("%s  %s  %s  revision %s  cursor %s", inLine(row[0]), inLine(row[1]), inLine(row[2]), inLine(row[3]), inLine(row[4]))
			})
			if err == nil && once {
				return errSeen
			}
			return err
		})
		switch {
		case errors.Is(err, errSeen), cmd.Context().Err() != nil: // which is how people end it
			return nil
		case ctx.Err() != nil:
			if once {
				return fmt.Errorf("no event within %s", timeout)
			}
			return nil
		case in.AfterCursor != "" && err != nil:
			return fmt.Errorf("%w; go on with --after %s", err, inLine(in.AfterCursor))
		}
		return err
	}}
	f := cmd.Flags()
	f.StringVar(&in.MailboxId, "mailbox", "", "ID of the mailbox")
	f.StringVar(&in.AfterCursor, "after", "", "begin after this cursor")
	f.BoolVar(&once, "once", false, "end after one event")
	f.DurationVar(&timeout, "timeout", 0, "end after this time, such as 30s; 0 never does")
	require(cmd, "mailbox")
	return cmd
}

func storage(c *connection) *cobra.Command {
	var p paging
	usage := &cobra.Command{Use: "usage", Short: "Show how much the mailboxes store", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		api, err := c.open(cmd)
		if err != nil {
			return err
		}
		u, err := api.StorageUsage(cmd.Context(), &commonv1.GetStorageUsageRequest{PageSize: p.size, PageToken: p.token})
		if err != nil {
			return err
		}
		return c.show(cmd, u, func(out *page) {
			size := func(n *int64) string {
				if n == nil {
					return ""
				}
				return bytesOf(*n)
			}
			total := u.GetFortTotals()
			if total == nil {
				total = &commonv1.StorageTotals{}
			}
			out.facts("As of", when(u.AsOf), "Yours to see", size(u.VisibleLiveBytes), "Whole Fort", size(total.LiveBytes), "To be deleted", size(total.PendingGcBytes))
			if u.Incomplete {
				out.line("Some of it was not measured.")
			}
			var rows [][]string
			for _, b := range u.Buckets {
				rows = append(rows, []string{b.Kind, b.Id, b.Name, size(b.LiveBytes)})
			}
			out.line("")
			out.table("No mailboxes.", []string{"KIND", "ID", "NAME", "SIZE"}, rows)
			out.next("--page-token", u.NextPageToken)
		})
	}}
	p.addFlags(usage)
	return group("storage", "See what Uplink stores", usage)
}
