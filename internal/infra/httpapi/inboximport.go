// SPDX-License-Identifier: Apache-2.0

package httpapi

import (
	"net/http"

	uplinkv1 "github.com/Work-Fort/Proto/gen/go/workfort/uplink/v1"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Uplink/internal/app"
	"github.com/Work-Fort/Uplink/internal/domain"
)

const (
	prefixInboxProtocol = "INBOX_IMPORT_PROTOCOL_"
	prefixImportMode    = "INBOX_IMPORT_MODE_"
	prefixImportState   = "INBOX_IMPORT_STATE_"
	prefixImportEnd     = "INBOX_IMPORT_REVOCATION_REASON_"
	prefixReader        = "INBOX_IMPORT_READER_KIND_"
	prefixProvenance    = "INBOUND_DELIVERY_PROVENANCE_"
)

func (s *server) inboxImportRoutes() {
	i := s.Imports
	// consent is handle for what only people may do, whatever else is wrong.
	consent := func(pattern string, body func() proto.Message, run func(r *http.Request, by domain.Caller, m proto.Message) (answer, error)) {
		s.handle(pattern, func(r *http.Request, by domain.Caller) (answer, error) {
			if err := i.MayConsent(r.Context(), by); err != nil {
				return answer{}, err
			}
			m := body()
			if err := readBody(r, m); err != nil {
				return answer{}, err
			}
			return run(r, by, m)
		})
	}

	s.handle("GET /v1/providers/{id}/inbox-import", func(r *http.Request, by domain.Caller) (answer, error) {
		if err := noQuery(r); err != nil {
			return answer{}, err
		}
		v, err := i.Import(r.Context(), by, r.PathValue("id"))
		return answer{http.StatusOK, &uplinkv1.GetInboxImportResponse{Binding: toImport(v)}}, err
	})
	consent("POST /v1/providers/{id}/inbox-import/preview", func() proto.Message { return &uplinkv1.PreviewInboxImportRequest{} },
		func(r *http.Request, by domain.Caller, body proto.Message) (answer, error) {
			m := body.(*uplinkv1.PreviewInboxImportRequest)
			p, err := i.Preview(r.Context(), by, r.PathValue("id"), m.MailboxId, enumName[domain.ImportMode](m.ImportMode, prefixImportMode),
				app.PageRequest{Size: m.ReadersPageSize, Token: m.ReadersPageToken})
			return answer{http.StatusOK, toImportPreview(p)}, err
		})
	consent("PUT /v1/providers/{id}/inbox-import", func() proto.Message { return &uplinkv1.SetInboxImportRequest{} },
		func(r *http.Request, by domain.Caller, body proto.Message) (answer, error) {
			v, err := i.Set(r.Context(), by, r.PathValue("id"), fromSetImport(body.(*uplinkv1.SetInboxImportRequest)))
			return answer{http.StatusOK, toImport(&v)}, err
		})
	consent("POST /v1/providers/{id}/inbox-import/revoke", func() proto.Message { return &uplinkv1.RevokeInboxImportRequest{} },
		func(r *http.Request, by domain.Caller, body proto.Message) (answer, error) {
			v, err := i.Revoke(r.Context(), by, r.PathValue("id"), body.(*uplinkv1.RevokeInboxImportRequest).ExpectedRevision)
			return answer{http.StatusOK, toImport(&v)}, err
		})
}

func fromSetImport(m *uplinkv1.SetInboxImportRequest) domain.SetInboxImport {
	return domain.SetInboxImport{MailboxID: m.MailboxId, Mode: enumName[domain.ImportMode](m.ImportMode, prefixImportMode),
		ExpectedConnectionRevision: m.ExpectedConnectionRevision, ExpectedMailboxRevision: m.ExpectedMailboxRevision, ExpectedBindingRevision: m.ExpectedBindingRevision,
		ExpectedFingerprint: m.ExpectedAccountFingerprint, ExpectedDigest: m.ExpectedConsentDigest, Confirm: m.Confirm, AcknowledgesWholeInbox: m.AcknowledgesWholeInbox}
}

func inboxProtocol(p domain.InboxProtocol) uplinkv1.InboxImportProtocol {
	return enum[uplinkv1.InboxImportProtocol](uplinkv1.InboxImportProtocol_value, prefixInboxProtocol, string(p))
}

func importMode(m domain.ImportMode) uplinkv1.InboxImportMode {
	return enum[uplinkv1.InboxImportMode](uplinkv1.InboxImportMode_value, prefixImportMode, string(m))
}

func class(c domain.MailboxClass) uplinkv1.MailboxClass {
	return enum[uplinkv1.MailboxClass](uplinkv1.MailboxClass_value, prefixClass, string(c))
}

func toSource(s domain.InboxSource) *uplinkv1.InboxImportSource {
	return &uplinkv1.InboxImportSource{Protocol: inboxProtocol(s.Protocol), Host: s.Host, Port: int32(s.Port), Username: s.Username, Folder: s.Folder, //nolint:gosec // a port
		AccountFingerprint: s.AccountFingerprint}
}

func toImport(v *app.InboxImportView) *uplinkv1.InboxImportBinding {
	if v == nil {
		return nil
	}
	out := &uplinkv1.InboxImportBinding{Id: v.ID, ConnectionId: v.ConnectionID, MailboxId: v.MailboxID, MailboxName: v.MailboxName, MailboxClass: class(v.MailboxClass),
		State: enum[uplinkv1.InboxImportState](uplinkv1.InboxImportState_value, prefixImportState, string(v.State)), ImportMode: importMode(v.Mode), Source: toSource(v.Source),
		Revision: v.Revision, ConsentDigest: v.ConsentDigest, PolicyRevision: v.PolicyRevision, BundlesVersion: v.BundlesVersion, AuthorizedBy: toActor(v.AuthorizedBy),
		AuthorizedAt: stamp(v.AuthorizedAt), RevokedAt: stamp(v.RevokedAt), CreatedAt: stamp(v.CreatedAt), UpdatedAt: stamp(v.UpdatedAt)}
	if v.State != domain.ImportActive {
		out.RevocationReason = enum[uplinkv1.InboxImportRevocationReason](uplinkv1.InboxImportRevocationReason_value, prefixImportEnd, string(v.Reason))
	}
	if v.RevokedBy.ID != "" {
		out.RevokedBy = toActor(v.RevokedBy)
	}
	return out
}

func toImportPreview(p app.InboxImportPreview) *uplinkv1.PreviewInboxImportResponse {
	out := &uplinkv1.PreviewInboxImportResponse{ConnectionId: p.Connection.ID, ConnectionRevision: p.Connection.Revision, Source: toSource(p.Source),
		MailboxId: p.Mailbox.ID, MailboxName: p.Mailbox.Name, MailboxClass: class(p.Mailbox.Class), MailboxRevision: p.Mailbox.Revision, ImportMode: importMode(p.Mode),
		EffectiveReadersTotal: proto.Int32(int32(p.Total)), NextReadersPageToken: p.Next, //nolint:gosec // people of one Fort
		IncludesAgents: proto.Bool(p.Agents), IncludesGroups: proto.Bool(p.Groups), IncludesEveryone: proto.Bool(p.Everyone),
		PolicyRevision: p.PolicyRevision, BundlesVersion: p.BundlesVersion, IncludesForwardsAliasesBcc: proto.Bool(true), VerifiesDomainOrSending: proto.Bool(false),
		ConsentDigest: p.Digest, ExistingBinding: toImport(p.Existing)}
	for _, r := range p.Readers {
		out.EffectiveReaders = append(out.EffectiveReaders, &uplinkv1.InboxImportReader{Principal: r.Principal,
			Kind: enum[uplinkv1.InboxImportReaderKind](uplinkv1.InboxImportReaderKind_value, prefixReader, string(r.Kind))})
	}
	return out
}

// provenance is only of inbound mail.
func provenance(d domain.Delivery) uplinkv1.InboundDeliveryProvenance {
	if d.Direction != domain.Inbound {
		return uplinkv1.InboundDeliveryProvenance_INBOUND_DELIVERY_PROVENANCE_UNSPECIFIED
	}
	return enum[uplinkv1.InboundDeliveryProvenance](uplinkv1.InboundDeliveryProvenance_value, prefixProvenance, string(d.Provenance))
}

func toImportProvenance(d domain.Delivery) *uplinkv1.InboxImportProvenance {
	if d.Direction != domain.Inbound || d.Provenance != domain.InboxImported || d.Import == nil {
		return nil
	}
	return &uplinkv1.InboxImportProvenance{BindingId: d.Import.BindingID, ConnectionId: d.Import.ConnectionID, Protocol: inboxProtocol(d.Import.Protocol),
		AccountLabel: d.Import.AccountLabel, Folder: d.Import.Folder}
}
