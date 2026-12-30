// SPDX-License-Identifier: Apache-2.0

package client

import (
	"context"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	uplinkv1 "github.com/Work-Fort/Proto/gen/go/workfort/uplink/v1"
	"google.golang.org/protobuf/proto"
)

// ask calls the path of IDs. Segments that callers write themselves are fine too.
func ask[M any, P interface {
	*M
	proto.Message
}](ctx context.Context, c *Client, method string, q, in proto.Message, segments ...string) (P, error) {
	if err := named(segments...); err != nil {
		return nil, err
	}
	at := path(segments...)
	if q != nil {
		at += query(q)
	}
	out := P(new(M))
	if err := c.call(ctx, method, at, in, out); err != nil {
		return nil, err
	}
	return out, nil
}

// Health returns nil when Uplink works.
func (c *Client) Health(ctx context.Context) error {
	return c.call(ctx, "GET", path("health"), nil, nil)
}

// Mailboxes lists the mailboxes that the caller may see.
func (c *Client) Mailboxes(ctx context.Context, q *uplinkv1.ListMailboxesRequest) (*uplinkv1.ListMailboxesResponse, error) {
	return ask[uplinkv1.ListMailboxesResponse](ctx, c, "GET", q, nil, "mailboxes")
}

// Mailbox returns one mailbox.
func (c *Client) Mailbox(ctx context.Context, mailbox string) (*uplinkv1.Mailbox, error) {
	return ask[uplinkv1.Mailbox](ctx, c, "GET", nil, nil, "mailboxes", mailbox)
}

// MailboxQuota returns what a mailbox has sent, and its caps.
func (c *Client) MailboxQuota(ctx context.Context, mailbox string) (*uplinkv1.MailboxQuotaStatus, error) {
	return ask[uplinkv1.MailboxQuotaStatus](ctx, c, "GET", nil, nil, "mailboxes", mailbox, "quota")
}

// CreateMailbox makes a mailbox.
func (c *Client) CreateMailbox(ctx context.Context, in *uplinkv1.CreateMailboxRequest) (*uplinkv1.Mailbox, error) {
	return ask[uplinkv1.Mailbox](ctx, c, "POST", nil, in, "mailboxes")
}

// UpdateMailbox changes the fields that are set.
func (c *Client) UpdateMailbox(ctx context.Context, mailbox string, in *uplinkv1.UpdateMailboxRequest) (*uplinkv1.Mailbox, error) {
	return ask[uplinkv1.Mailbox](ctx, c, "PATCH", nil, in, "mailboxes", mailbox)
}

// Senders lists the identities that a mailbox can send from.
func (c *Client) Senders(ctx context.Context, q *uplinkv1.ListSenderIdentitiesRequest) (*uplinkv1.ListSenderIdentitiesResponse, error) {
	return ask[uplinkv1.ListSenderIdentitiesResponse](ctx, c, "GET", q, nil, "sender-identities")
}

// Deliveries lists the mail of a mailbox.
func (c *Client) Deliveries(ctx context.Context, mailbox string, q *uplinkv1.ListDeliveriesRequest) (*uplinkv1.ListDeliveriesResponse, error) {
	return ask[uplinkv1.ListDeliveriesResponse](ctx, c, "GET", q, nil, "mailboxes", mailbox, "deliveries")
}

// Delivery returns one message with its content.
func (c *Client) Delivery(ctx context.Context, mailbox, delivery string) (*uplinkv1.Delivery, error) {
	return ask[uplinkv1.Delivery](ctx, c, "GET", nil, nil, "mailboxes", mailbox, "deliveries", delivery)
}

// UpdateDelivery marks or moves a message.
func (c *Client) UpdateDelivery(ctx context.Context, mailbox, delivery string, in *uplinkv1.UpdateDeliveryRequest) (*uplinkv1.Delivery, error) {
	return ask[uplinkv1.Delivery](ctx, c, "PATCH", nil, in, "mailboxes", mailbox, "deliveries", delivery)
}

// DeliveryLink returns a link to a file of a message.
func (c *Client) DeliveryLink(ctx context.Context, mailbox, delivery, attachment string) (*uplinkv1.AttachmentDownloadLink, error) {
	return c.link(ctx, "mailboxes", mailbox, "deliveries", delivery, "attachments", attachment, "download-link")
}

// Drafts lists the drafts of a mailbox.
func (c *Client) Drafts(ctx context.Context, mailbox string, q *uplinkv1.ListDraftsRequest) (*uplinkv1.ListDraftsResponse, error) {
	return ask[uplinkv1.ListDraftsResponse](ctx, c, "GET", q, nil, "mailboxes", mailbox, "drafts")
}

// Draft returns one draft.
func (c *Client) Draft(ctx context.Context, mailbox, draft string) (*uplinkv1.Draft, error) {
	return ask[uplinkv1.Draft](ctx, c, "GET", nil, nil, "mailboxes", mailbox, "drafts", draft)
}

// CreateDraft makes a draft.
func (c *Client) CreateDraft(ctx context.Context, mailbox string, in *uplinkv1.CreateDraftRequest) (*uplinkv1.Draft, error) {
	return ask[uplinkv1.Draft](ctx, c, "POST", nil, in, "mailboxes", mailbox, "drafts")
}

// UpdateDraft replaces the whole content of a draft.
func (c *Client) UpdateDraft(ctx context.Context, mailbox, draft string, in *uplinkv1.UpdateDraftRequest) (*uplinkv1.Draft, error) {
	return ask[uplinkv1.Draft](ctx, c, "PUT", nil, in, "mailboxes", mailbox, "drafts", draft)
}

// DeleteDraft deletes a draft.
func (c *Client) DeleteDraft(ctx context.Context, mailbox, draft string, revision int64) error {
	if err := named(mailbox, draft); err != nil {
		return err
	}
	return c.call(ctx, "DELETE", path("mailboxes", mailbox, "drafts", draft)+query(&uplinkv1.DeleteDraftRequest{ExpectedRevision: revision}), nil, nil)
}

// Detach takes a file off a draft.
func (c *Client) Detach(ctx context.Context, mailbox, draft, attachment string, revision int64) (*uplinkv1.Draft, error) {
	return ask[uplinkv1.Draft](ctx, c, "DELETE", &uplinkv1.DeleteDraftAttachmentRequest{ExpectedRevision: revision}, nil,
		"mailboxes", mailbox, "drafts", draft, "attachments", attachment)
}

// DraftLink returns a link to a file of a draft.
func (c *Client) DraftLink(ctx context.Context, mailbox, draft, attachment string) (*uplinkv1.AttachmentDownloadLink, error) {
	return c.link(ctx, "mailboxes", mailbox, "drafts", draft, "attachments", attachment, "download-link")
}

// RequestReview asks people to look at a draft.
func (c *Client) RequestReview(ctx context.Context, mailbox, draft string, in *uplinkv1.RequestDraftReviewRequest) (*uplinkv1.Draft, error) {
	return ask[uplinkv1.Draft](ctx, c, "POST", nil, in, "mailboxes", mailbox, "drafts", draft, "request-review")
}

// Submit sends a draft.
func (c *Client) Submit(ctx context.Context, mailbox, draft string, in *uplinkv1.SubmitDraftRequest) (*uplinkv1.Submission, error) {
	return ask[uplinkv1.Submission](ctx, c, "POST", nil, in, "mailboxes", mailbox, "drafts", draft, "submit")
}

// Submissions lists what a mailbox has sent, or tried to.
func (c *Client) Submissions(ctx context.Context, mailbox string, q *uplinkv1.ListSubmissionsRequest) (*uplinkv1.ListSubmissionsResponse, error) {
	return ask[uplinkv1.ListSubmissionsResponse](ctx, c, "GET", q, nil, "mailboxes", mailbox, "submissions")
}

// Submission returns one submission.
func (c *Client) Submission(ctx context.Context, mailbox, submission string) (*uplinkv1.Submission, error) {
	return ask[uplinkv1.Submission](ctx, c, "GET", nil, nil, "mailboxes", mailbox, "submissions", submission)
}

// Events lists the events of a mailbox after a cursor.
func (c *Client) Events(ctx context.Context, q *uplinkv1.ListMailboxEventsRequest) (*uplinkv1.ListMailboxEventsResponse, error) {
	return ask[uplinkv1.ListMailboxEventsResponse](ctx, c, "GET", q, nil, "events")
}

// StorageUsage returns what the mailboxes store.
func (c *Client) StorageUsage(ctx context.Context, q *commonv1.GetStorageUsageRequest) (*commonv1.StorageUsage, error) {
	return ask[commonv1.StorageUsage](ctx, c, "GET", q, nil, "storage", "usage")
}
