// SPDX-License-Identifier: Apache-2.0

package httpapi

import (
	"fmt"
	"net/http"
	"strings"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	uplinkv1 "github.com/Work-Fort/Proto/gen/go/workfort/uplink/v1"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Uplink/internal/app"
	"github.com/Work-Fort/Uplink/internal/domain"
)

const (
	prefixFolder     = "DELIVERY_FOLDER_"
	prefixAuth       = "MAIL_AUTH_RESULT_"
	prefixDraft      = "DRAFT_STATUS_"
	prefixSubmission = "SUBMISSION_STATE_"
	prefixRecipient  = "SUBMISSION_RECIPIENT_STATE_"
	prefixHeader     = "RECIPIENT_HEADER_KIND_"
	prefixFailure    = "SUBMISSION_FAILURE_REASON_"
	prefixReason     = "QUARANTINE_REASON_"
	prefixOutcome    = "REPROCESS_OUTCOME_"
)

// optional is the name of a filter, or "" when it is left out.
func optional[S ~string, E interface {
	~int32
	String() string
}](v *E, prefix string) S {
	if v == nil {
		return ""
	}
	return enumName[S](*v, prefix)
}

func (s *server) mailRoutes() {
	const box = "/v1/mailboxes/{id}"
	m := s.Mail

	// Deliveries.
	s.handle("GET "+box+"/deliveries", func(r *http.Request, by domain.Caller) (answer, error) {
		var q uplinkv1.ListDeliveriesRequest
		if err := readQuery(r, &q); err != nil {
			return answer{}, err
		}
		found, next, err := m.Deliveries(r.Context(), by, domain.DeliveryFilter{MailboxID: r.PathValue("id"), Label: q.Label, Unread: q.UnreadOnly, Starred: q.GetStarredOnly(), Important: q.GetImportantOnly(),
			Folder: optional[domain.Folder](q.Folder, prefixFolder)}, q.Q, app.PageRequest{Size: q.PageSize, Token: q.PageToken})
		if err != nil {
			return answer{}, err
		}
		out := &uplinkv1.ListDeliveriesResponse{NextPageToken: next}
		for _, d := range found {
			out.Deliveries = append(out.Deliveries, toSummary(d))
		}
		return ok(out)
	})
	s.handle("GET "+box+"/deliveries/{delivery}", func(r *http.Request, by domain.Caller) (answer, error) {
		if err := noQuery(r); err != nil {
			return answer{}, err
		}
		d, c, err := m.Delivery(r.Context(), by, r.PathValue("id"), r.PathValue("delivery"))
		return answer{http.StatusOK, toDelivery(d, c)}, err
	})
	s.handle("PATCH "+box+"/deliveries/{delivery}", func(r *http.Request, by domain.Caller) (answer, error) {
		var in uplinkv1.UpdateDeliveryRequest
		if err := readBody(r, &in); err != nil {
			return answer{}, err
		}
		p := domain.DeliveryPatch{ExpectedRevision: in.ExpectedRevision, Read: in.IsRead, Starred: in.IsStarred, Important: in.IsImportant, AddLabels: in.AddLabels, RemoveLabels: in.RemoveLabels}
		if in.Folder != nil {
			to := enumName[domain.Folder](in.GetFolder(), prefixFolder)
			p.Folder = &to
		}
		d, c, err := m.UpdateDelivery(r.Context(), by, r.PathValue("id"), r.PathValue("delivery"), p)
		return answer{http.StatusOK, toDelivery(d, c)}, err
	})
	s.handle("POST "+box+"/deliveries/{delivery}/attachments/{attachment}/download-link", func(r *http.Request, by domain.Caller) (answer, error) {
		if err := noQuery(r); err != nil {
			return answer{}, err
		}
		l, err := m.DeliveryLink(r.Context(), by, r.PathValue("id"), r.PathValue("delivery"), r.PathValue("attachment"))
		return answer{http.StatusOK, toLink(l)}, err
	})

	// Drafts.
	s.handle("GET "+box+"/drafts", func(r *http.Request, by domain.Caller) (answer, error) {
		var q uplinkv1.ListDraftsRequest
		if err := readQuery(r, &q); err != nil {
			return answer{}, err
		}
		found, next, err := m.Drafts(r.Context(), by, r.PathValue("id"), optional[domain.DraftStatus](q.Status, prefixDraft),
			app.PageRequest{Size: q.PageSize, Token: q.PageToken})
		if err != nil {
			return answer{}, err
		}
		out := &uplinkv1.ListDraftsResponse{NextPageToken: next}
		for _, d := range found {
			out.Drafts = append(out.Drafts, toDraft(d))
		}
		return ok(out)
	})
	s.handle("POST "+box+"/drafts", func(r *http.Request, by domain.Caller) (answer, error) {
		var in uplinkv1.CreateDraftRequest
		if err := readBody(r, &in); err != nil {
			return answer{}, err
		}
		d, err := m.CreateDraft(r.Context(), by, r.PathValue("id"), draftContent(&in))
		return answer{http.StatusCreated, toDraft(d)}, err
	})
	const draft = box + "/drafts/{draft}"
	s.handle("GET "+draft, func(r *http.Request, by domain.Caller) (answer, error) {
		if err := noQuery(r); err != nil {
			return answer{}, err
		}
		d, err := m.Draft(r.Context(), by, r.PathValue("id"), r.PathValue("draft"))
		return answer{http.StatusOK, toDraft(d)}, err
	})
	s.handle("PUT "+draft, func(r *http.Request, by domain.Caller) (answer, error) {
		var in uplinkv1.UpdateDraftRequest
		if err := readBody(r, &in); err != nil {
			return answer{}, err
		}
		d, err := m.UpdateDraft(r.Context(), by, r.PathValue("id"), r.PathValue("draft"), in.ExpectedRevision, draftContent(&in))
		return answer{http.StatusOK, toDraft(d)}, err
	})
	s.handle("DELETE "+draft, func(r *http.Request, by domain.Caller) (answer, error) {
		var q uplinkv1.DeleteDraftRequest
		if err := readQuery(r, &q); err != nil {
			return answer{}, err
		}
		return answer{status: http.StatusNoContent}, m.DeleteDraft(r.Context(), by, r.PathValue("id"), r.PathValue("draft"), q.ExpectedRevision)
	})
	s.handle("POST "+draft+"/attachments/upload-intent", func(r *http.Request, by domain.Caller) (answer, error) {
		var in uplinkv1.CreateDraftAttachmentUploadIntentRequest
		if err := readBody(r, &in); err != nil {
			return answer{}, err
		}
		u, signed, err := m.UploadIntent(r.Context(), by, r.PathValue("id"), r.PathValue("draft"), in.ExpectedRevision,
			domain.StoredObject{Filename: in.Filename, MediaType: in.MediaType, SizeBytes: in.SizeBytes, SHA256: in.Sha256})
		return answer{http.StatusCreated, &uplinkv1.DraftAttachmentUploadIntent{AttachmentId: u.AttachmentID, UploadUrl: signed.URL,
			ExpiresAt: stamp(u.ExpiresAt), RequiredHeaders: signed.Headers}}, err
	})
	s.handle("POST "+draft+"/attachments/{attachment}/finalize", func(r *http.Request, by domain.Caller) (answer, error) {
		var in uplinkv1.FinalizeDraftAttachmentRequest
		if err := readBody(r, &in); err != nil {
			return answer{}, err
		}
		d, err := m.Finalize(r.Context(), by, r.PathValue("id"), r.PathValue("draft"), r.PathValue("attachment"), in.ExpectedRevision)
		return answer{http.StatusOK, toDraft(d)}, err
	})
	s.handle("DELETE "+draft+"/attachments/{attachment}", func(r *http.Request, by domain.Caller) (answer, error) {
		var q uplinkv1.DeleteDraftAttachmentRequest
		if err := readQuery(r, &q); err != nil {
			return answer{}, err
		}
		d, err := m.DeleteAttachment(r.Context(), by, r.PathValue("id"), r.PathValue("draft"), r.PathValue("attachment"), q.ExpectedRevision)
		return answer{http.StatusOK, toDraft(d)}, err
	})
	s.handle("POST "+draft+"/attachments/{attachment}/download-link", func(r *http.Request, by domain.Caller) (answer, error) {
		if err := noQuery(r); err != nil {
			return answer{}, err
		}
		l, err := m.DraftLink(r.Context(), by, r.PathValue("id"), r.PathValue("draft"), r.PathValue("attachment"))
		return answer{http.StatusOK, toLink(l)}, err
	})
	s.handle("POST "+draft+"/request-review", func(r *http.Request, by domain.Caller) (answer, error) {
		var in uplinkv1.RequestDraftReviewRequest
		if err := readBody(r, &in); err != nil {
			return answer{}, err
		}
		d, err := m.RequestReview(r.Context(), by, r.PathValue("id"), r.PathValue("draft"), in.ExpectedRevision, in.ExpectedSnapshotHash)
		return answer{http.StatusOK, toDraft(d)}, err
	})
	s.handle("POST "+draft+"/submit", func(r *http.Request, by domain.Caller) (answer, error) {
		var in uplinkv1.SubmitDraftRequest
		if err := readBody(r, &in); err != nil {
			return answer{}, err
		}
		sub, err := m.Submit(r.Context(), by, r.PathValue("id"), r.PathValue("draft"), app.SubmitDraft{ExpectedRevision: in.ExpectedRevision,
			SnapshotHash: in.ExpectedSnapshotHash, IdempotencyKey: in.IdempotencyKey})
		return answer{http.StatusAccepted, toSubmission(sub)}, err
	})
	s.handle("POST "+draft+"/submit-authorized", func(r *http.Request, by domain.Caller) (answer, error) {
		var in uplinkv1.SubmitAuthorizedDraftRequest
		if err := readBody(r, &in); err != nil {
			return answer{}, err
		}
		sub, err := m.SubmitAuthorized(r.Context(), by, r.PathValue("id"), r.PathValue("draft"), authorizedSubmit(&in))
		return answer{http.StatusAccepted, toSubmission(sub)}, err
	})

	// Submissions.
	s.handle("GET "+box+"/submissions", func(r *http.Request, by domain.Caller) (answer, error) {
		var q uplinkv1.ListSubmissionsRequest
		if err := readQuery(r, &q); err != nil {
			return answer{}, err
		}
		found, next, err := m.Submissions(r.Context(), by, r.PathValue("id"), optional[domain.SubmissionState](q.State, prefixSubmission),
			app.PageRequest{Size: q.PageSize, Token: q.PageToken})
		if err != nil {
			return answer{}, err
		}
		out := &uplinkv1.ListSubmissionsResponse{NextPageToken: next}
		for _, sub := range found {
			out.Submissions = append(out.Submissions, toSubmission(sub))
		}
		return ok(out)
	})
	s.handle("GET "+box+"/submissions/{submission}", func(r *http.Request, by domain.Caller) (answer, error) {
		if err := noQuery(r); err != nil {
			return answer{}, err
		}
		sub, err := m.Submission(r.Context(), by, r.PathValue("id"), r.PathValue("submission"))
		return answer{http.StatusOK, toSubmission(sub)}, err
	})

	// Quarantine.
	s.handle("GET /v1/quarantine", func(r *http.Request, by domain.Caller) (answer, error) {
		var q uplinkv1.ListQuarantinedItemsRequest
		if err := readQuery(r, &q); err != nil {
			return answer{}, err
		}
		found, next, err := s.Inbound.Quarantined(r.Context(), by, app.PageRequest{Size: q.PageSize, Token: q.PageToken})
		if err != nil {
			return answer{}, err
		}
		out := &uplinkv1.ListQuarantinedItemsResponse{NextPageToken: next}
		for _, i := range found {
			out.Items = append(out.Items, toQuarantined(i))
		}
		return ok(out)
	})
	s.handle("GET /v1/quarantine/{id}", func(r *http.Request, by domain.Caller) (answer, error) {
		m, err := s.Inbound.QuarantinedMessage(r.Context(), by, r.PathValue("id"))
		if err != nil {
			return answer{}, err
		}
		out := &uplinkv1.QuarantinedMessage{Item: toQuarantined(m.Item), BodyText: m.Content.BodyText, Cc: toMailAddresses(m.Content.Cc), ClaimedRecipients: m.Claimed}
		for n, f := range m.Content.Attachments {
			out.Attachments = append(out.Attachments, &uplinkv1.AttachmentRef{Id: fmt.Sprintf("%s_%d", m.Item.ID, n+1), Filename: f.Filename, MediaType: f.MediaType, SizeBytes: f.SizeBytes, Sha256: f.SHA256})
		}
		return ok(out)
	})
	s.handle("POST /v1/quarantine/{id}/discard", func(r *http.Request, by domain.Caller) (answer, error) {
		var in uplinkv1.DiscardQuarantinedRequest
		if err := readBody(r, &in); err != nil {
			return answer{}, err
		}
		return answer{status: http.StatusNoContent}, s.Inbound.Discard(r.Context(), by, r.PathValue("id"), in.ExpectedRevision)
	})
	s.handle("POST /v1/quarantine/{id}/reprocess", func(r *http.Request, by domain.Caller) (answer, error) {
		var in uplinkv1.ReprocessQuarantinedRequest
		if err := readBody(r, &in); err != nil {
			return answer{}, err
		}
		var o app.ReprocessOutcome
		var err error
		if in.TargetMailboxId == "" {
			o, err = s.Inbound.Reprocess(r.Context(), by, r.PathValue("id"), in.ExpectedRevision, in.IdempotencyKey)
		} else {
			o, err = s.Inbound.Release(r.Context(), by, r.PathValue("id"), in.TargetMailboxId, in.ExpectedRevision, in.IdempotencyKey)
		}
		return answer{http.StatusOK, &uplinkv1.ReprocessQuarantinedResponse{QuarantineId: r.PathValue("id"),
			Outcome: enum[uplinkv1.ReprocessOutcome](uplinkv1.ReprocessOutcome_value, prefixOutcome, string(o))}}, err
	})
}

func toQuarantined(i domain.QuarantinedItem) *uplinkv1.QuarantinedItem {
	out := &uplinkv1.QuarantinedItem{Id: i.ID, ConnectionId: i.ConnectionID, ReceivedAt: stamp(i.ReceivedAt), SizeBytes: i.SizeBytes,
		Reason:                 enum[uplinkv1.QuarantineReason](uplinkv1.QuarantineReason_value, prefixReason, string(i.Reason)),
		ClaimedRecipientsCount: i.ClaimedRecipients, Revision: i.Revision, RetentionExpiresAt: stamp(i.RetentionExpiresAt)}
	if s := i.Summary; s != nil {
		out.To, out.Subject = toMailAddresses(s.To), s.Subject
		if s.From != (domain.EmailAddress{}) {
			out.From = toMailAddresses([]domain.EmailAddress{s.From})[0]
		}
	}
	return out
}

func toMailAddresses(l []domain.EmailAddress) (out []*uplinkv1.MailAddress) {
	for _, a := range l {
		out = append(out, &uplinkv1.MailAddress{Address: a.Address, DisplayName: a.DisplayName})
	}
	return out
}

func toActor(a domain.Actor) *commonv1.ActorRef {
	if a.Kind != domain.KindUser {
		return &commonv1.ActorRef{Kind: string(a.Kind), Id: a.ID}
	}
	out := &commonv1.ActorRef{Kind: string(a.Kind), Subject: a.ID}
	if a.Issuer != "" {
		out.Issuer = &a.Issuer
	}
	return out
}

func toAddress(a domain.EmailAddress) *uplinkv1.EmailAddress {
	return &uplinkv1.EmailAddress{Address: a.Address, DisplayName: a.DisplayName}
}

func toAddresses(l []domain.EmailAddress) (out []*uplinkv1.EmailAddress) {
	for _, a := range l {
		out = append(out, toAddress(a))
	}
	return out
}

func addresses(l []*uplinkv1.EmailAddress) (out []domain.EmailAddress) {
	for _, a := range l {
		out = append(out, domain.EmailAddress{Address: a.GetAddress(), DisplayName: a.GetDisplayName()})
	}
	return out
}

func toFiles(l []domain.Attachment) (out []*uplinkv1.AttachmentRef) {
	for _, a := range l {
		out = append(out, &uplinkv1.AttachmentRef{Id: a.ID, Filename: a.Filename, MediaType: a.MediaType, SizeBytes: a.SizeBytes, Sha256: a.SHA256, Removed: a.Removed})
	}
	return out
}

func toLink(l app.Link) *uplinkv1.AttachmentDownloadLink {
	return &uplinkv1.AttachmentDownloadLink{Url: l.URL, ExpiresAt: stamp(l.ExpiresAt), Filename: l.File.Filename, MediaType: l.File.MediaType,
		SizeBytes: l.File.SizeBytes, Sha256: l.File.SHA256}
}

func toSummary(d domain.DeliverySummary) *uplinkv1.DeliverySummary {
	return &uplinkv1.DeliverySummary{Id: d.ID, MailboxId: d.MailboxID, ThreadKey: d.ThreadKey, Direction: direction(d.Direction), Folder: folder(d.Folder),
		IsRead: proto.Bool(d.Read), IsStarred: proto.Bool(d.Starred), IsImportant: proto.Bool(d.Important), Labels: d.Labels, ReceivedAt: stamp(d.ReceivedAt), SentAt: stamp(d.SentAt), Revision: d.Revision,
		From: toAddress(d.From), To: toAddresses(d.To), Subject: d.Subject, Snippet: proto.String(d.Snippet), InboundProvenance: provenance(d.Delivery), AttachmentCount: int32(d.AttachmentCount)} //nolint:gosec // a few files
}

func direction(d domain.Direction) uplinkv1.MailDirection {
	return enum[uplinkv1.MailDirection](uplinkv1.MailDirection_value, prefixDirection, string(d))
}

func folder(f domain.Folder) uplinkv1.DeliveryFolder {
	return enum[uplinkv1.DeliveryFolder](uplinkv1.DeliveryFolder_value, prefixFolder, string(f))
}

// authResult takes the words of the Authentication-Results header, such as "softfail".
func authResult(s string) uplinkv1.MailAuthResult {
	flat := func(s string) string { return strings.ReplaceAll(strings.ToUpper(s), "_", "") }
	for name, v := range uplinkv1.MailAuthResult_value {
		if v != 0 && flat(strings.TrimPrefix(name, prefixAuth)) == flat(s) {
			return uplinkv1.MailAuthResult(v)
		}
	}
	return uplinkv1.MailAuthResult_MAIL_AUTH_RESULT_UNSPECIFIED
}

func toDelivery(d domain.Delivery, c domain.MessageContent) *uplinkv1.Delivery {
	out := &uplinkv1.Delivery{Id: d.ID, MailboxId: d.MailboxID, ThreadKey: d.ThreadKey, Direction: direction(d.Direction), Folder: folder(d.Folder),
		IsRead: proto.Bool(d.Read), IsStarred: proto.Bool(d.Starred), IsImportant: proto.Bool(d.Important), Labels: d.Labels, ReceivedAt: stamp(d.ReceivedAt), SentAt: stamp(c.SentAt), Revision: d.Revision,
		From: toAddress(c.From), ReplyTo: toAddresses(c.ReplyTo), To: toAddresses(c.To), Cc: toAddresses(c.Cc), Subject: c.Subject, BodyText: c.BodyText,
		BodyBlocks: toBlocks(domain.DecodeBlocks(c.Blocks)), HasHtmlSource: c.HasHTML, Attachments: toFiles(d.Attachments),
		InboundProvenance: provenance(d), InboxImport: toImportProvenance(d)}
	if d.Direction == domain.Outbound {
		out.Bcc, out.SubmissionId = toAddresses(d.Bcc), d.SubmissionID
	} else if c.SPF+c.DKIM+c.DMARC != "" { // else nothing is known
		out.AuthSignals = &uplinkv1.MailAuthSignals{Spf: authResult(c.SPF), Dkim: authResult(c.DKIM), Dmarc: authResult(c.DMARC)}
	}
	return out
}

func toBlocks(l []domain.BodyBlock) (out []*uplinkv1.BodyBlock) {
	for _, b := range l {
		switch {
		case b.Paragraph != nil:
			out = append(out, &uplinkv1.BodyBlock{Block: &uplinkv1.BodyBlock_Paragraph{Paragraph: &uplinkv1.BodyParagraph{Spans: toSpans(b.Paragraph)}}})
		case b.List != nil:
			list := &uplinkv1.BodyList{Ordered: b.List.Ordered}
			for _, item := range b.List.Items {
				list.Items = append(list.Items, &uplinkv1.BodyListItem{Blocks: toBlocks(item)})
			}
			out = append(out, &uplinkv1.BodyBlock{Block: &uplinkv1.BodyBlock_List{List: list}})
		default:
			out = append(out, &uplinkv1.BodyBlock{Block: &uplinkv1.BodyBlock_Quote{Quote: &uplinkv1.BodyQuote{Blocks: toBlocks(b.Quote)}}})
		}
	}
	return out
}

func toSpans(l []domain.BodySpan) (out []*uplinkv1.BodySpan) {
	for _, s := range l {
		switch {
		case s.Emphasis != nil:
			out = append(out, &uplinkv1.BodySpan{Span: &uplinkv1.BodySpan_Emphasis{Emphasis: &uplinkv1.BodyEmphasis{Strong: s.Strong, Spans: toSpans(s.Emphasis)}}})
		case s.Href != "":
			out = append(out, &uplinkv1.BodySpan{Span: &uplinkv1.BodySpan_Link{Link: &uplinkv1.BodyLink{Href: s.Href, Text: s.Text}}})
		default:
			out = append(out, &uplinkv1.BodySpan{Span: &uplinkv1.BodySpan_Text{Text: s.Text}})
		}
	}
	return out
}

// draftContent reads what creating and updating a draft have in common.
func draftContent(m interface {
	GetSenderIdentityId() string
	GetReplyTo() []*uplinkv1.EmailAddress
	GetTo() []*uplinkv1.EmailAddress
	GetCc() []*uplinkv1.EmailAddress
	GetBcc() []*uplinkv1.EmailAddress
	GetSubject() string
	GetBodyText() string
	GetBodyHtml() string
	GetInReplyToDeliveryId() string
}) domain.DraftContent {
	return domain.DraftContent{SenderIdentityID: m.GetSenderIdentityId(), ReplyTo: addresses(m.GetReplyTo()), To: addresses(m.GetTo()), Cc: addresses(m.GetCc()),
		Bcc: addresses(m.GetBcc()), Subject: m.GetSubject(), BodyText: m.GetBodyText(), BodyHTML: m.GetBodyHtml(), InReplyTo: m.GetInReplyToDeliveryId()}
}

func toDraft(d domain.Draft) *uplinkv1.Draft {
	out := &uplinkv1.Draft{Id: d.ID, MailboxId: d.MailboxID, Author: toActor(d.Author), SenderIdentityId: d.SenderIdentityID, From: toAddress(d.From),
		ReplyTo: toAddresses(d.ResolvedReplyTo()), To: toAddresses(d.To), Cc: toAddresses(d.Cc), Bcc: toAddresses(d.Bcc), Subject: d.Subject, BodyText: d.BodyText,
		InReplyToDeliveryId: d.InReplyTo, Attachments: toFiles(d.Attachments), Status: enum[uplinkv1.DraftStatus](uplinkv1.DraftStatus_value, prefixDraft, string(d.Status)),
		Revision: d.Revision, SnapshotHash: d.SnapshotHash(), CreatedAt: stamp(d.CreatedAt), UpdatedAt: stamp(d.UpdatedAt)}
	if d.BodyHTML != "" {
		out.BodyHtml = &d.BodyHTML
	}
	return out
}

func toSubmission(s domain.Submission) *uplinkv1.Submission {
	failure := func(f domain.FailureReason) uplinkv1.SubmissionFailureReason {
		return enum[uplinkv1.SubmissionFailureReason](uplinkv1.SubmissionFailureReason_value, prefixFailure, string(f))
	}
	out := &uplinkv1.Submission{Id: s.ID, MailboxId: s.MailboxID, DraftId: s.DraftID, SenderIdentityId: s.SenderIdentityID, SubmittedBy: toActor(s.SubmittedBy),
		SnapshotHash: s.SnapshotHash, RecipientCount: int32(len(s.Recipients)), State: enum[uplinkv1.SubmissionState](uplinkv1.SubmissionState_value, prefixSubmission, string(s.State)), //nolint:gosec // bounded by the draft
		FailureReason: failure(s.FailureReason), RetryAfter: stamp(s.RetryAfter), DeliveryId: s.DeliveryID, Revision: s.Revision, CreatedAt: stamp(s.CreatedAt), UpdatedAt: stamp(s.UpdatedAt)}
	if s.ApprovedBy != nil {
		out.ApprovedBy = toActor(*s.ApprovedBy)
	}
	if p := s.Authorization; p != nil {
		out.AgentAuthorization = &uplinkv1.AgentSendProvenance{AuthorizationId: p.AuthorizationID, AuthorizationRevision: p.Revision, AuthorizedBy: toActor(p.AuthorizedBy)}
	}
	for _, r := range s.Recipients {
		out.Recipients = append(out.Recipients, &uplinkv1.SubmissionRecipientOutcome{Address: r.Address, UpdatedAt: stamp(r.UpdatedAt), FailureReason: failure(r.FailureReason),
			HeaderKind: enum[uplinkv1.RecipientHeaderKind](uplinkv1.RecipientHeaderKind_value, prefixHeader, string(r.Header)),
			State:      enum[uplinkv1.SubmissionRecipientState](uplinkv1.SubmissionRecipientState_value, prefixRecipient, string(r.State))})
	}
	return out
}
