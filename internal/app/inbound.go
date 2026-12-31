// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/Work-Fort/Uplink/internal/domain"
)

const (
	quarantineLifetime = 30 * 24 * time.Hour
	maxInboundBytes    = 40 << 20
	maxInboundFiles    = 100
	maxInboundText     = 2 << 20
	maxInboundHeaders  = 1000 // addresses
	// maxClaimedDomains bounds the lookups that a forged message can cause.
	maxClaimedDomains = 50
)

// InboundStores are the stores that inbound mail needs.
type InboundStores struct {
	Mailboxes  domain.MailboxStore
	Deliveries domain.DeliveryStore
	Routes     domain.RouteStore
	Quarantine domain.QuarantineStore
	Requests   domain.IdempotencyStore
	Garbage    domain.GarbageStore
}

// Inbound routes mail that arrives, and has the quarantine for what it can't.
type Inbound struct {
	stores  InboundStores
	access  *Authorizer
	objects domain.ObjectStore
	html    domain.HTMLReader
	pages   *Pager
	now     func() time.Time
}

// NewInbound returns an Inbound.
func NewInbound(stores InboundStores, access *Authorizer, objects domain.ObjectStore, html domain.HTMLReader, pages *Pager, now func() time.Time) *Inbound {
	return &Inbound{stores, access, orMissing(objects), html, pages, now}
}

// route is where the envelope of a message leads.
type route struct {
	mailboxes []domain.Mailbox
	unknown   []string // proven, but no mailbox has the address
	unproven  []string
}

// route goes by the provider's envelope alone. A recipient outside of the domains
// that this connection receives for isn't this Fort's, and is left out.
func (i *Inbound) route(ctx context.Context, connectionID string, envelope []string) (r route, err error) {
	seen := map[string]bool{}
	for _, raw := range envelope {
		address, name, err := domain.NormalizeAddress("recipient", raw)
		if err != nil || seen[address] {
			continue
		}
		seen[address] = true
		d, err := i.stores.Routes.DomainNamed(ctx, name)
		if errors.Is(err, domain.ErrNotFound) || err == nil && d.Inbound.ConnectionID != connectionID {
			continue
		} else if err != nil {
			return r, err
		}
		if !d.Proven(domain.Inbound) {
			r.unproven = append(r.unproven, address)
			continue
		}
		m, err := i.stores.Routes.MailboxWithAddress(ctx, address)
		if errors.Is(err, domain.ErrNotFound) {
			r.unknown = append(r.unknown, address)
			continue
		} else if err != nil {
			return r, err
		}
		if !seen["mailbox "+m.ID] {
			seen["mailbox "+m.ID] = true
			r.mailboxes = append(r.mailboxes, m)
		}
	}
	return r, nil
}

func overLimit(m domain.InboundMessage) bool {
	files := 0
	for _, f := range m.Files {
		if len(f.Data) > domain.MaxFileBytes {
			return true
		}
		files += len(f.Data)
	}
	c := m.Content
	return max(m.SizeBytes, int64(files)) > maxInboundBytes || len(m.Files) > maxInboundFiles || len(m.HTML) > maxInboundText || len(c.BodyText) > maxInboundText ||
		len(c.To)+len(c.Cc)+len(c.ReplyTo) > maxInboundHeaders
}

// claims counts the addresses of domains that the connection receives for, among
// all that the message names.
func (i *Inbound) claims(ctx context.Context, connectionID string, m domain.InboundMessage) (n int, err error) {
	named := append(slices.Clone(m.EnvelopeRecipients), m.Claimed...)
	for _, a := range slices.Concat(m.Content.To, m.Content.Cc) {
		named = append(named, a.Address)
	}
	seen, ours := map[string]bool{}, map[string]bool{}
	for _, raw := range named {
		address, name, err := domain.NormalizeAddress("recipient", raw)
		if err != nil || seen[address] {
			continue
		}
		seen[address] = true
		known, looked := ours[name]
		if !looked {
			if len(ours) == maxClaimedDomains {
				continue
			}
			d, err := i.stores.Routes.DomainNamed(ctx, name)
			if err != nil && !errors.Is(err, domain.ErrNotFound) {
				return 0, err
			}
			known = err == nil && d.Inbound.ConnectionID == connectionID
			ours[name] = known
		}
		if known {
			n++
		}
	}
	return n, nil
}

func dropped(connectionID string) {
	slog.Warn("dropped mail that isn't known to be for this Fort", "connection_id", connectionID)
}

// unproven puts mail into quarantine that nothing trusted has a destination for.
// When it doesn't even name a domain of the connection it can be another Fort's,
// and then nobody here learns of it.
func (i *Inbound) unproven(ctx context.Context, connectionID string, m domain.InboundMessage, why domain.QuarantineReason) error {
	n, err := i.claims(ctx, connectionID, m)
	if err != nil {
		return err
	}
	if n == 0 {
		dropped(connectionID)
		return nil
	}
	if n > 1 && why == domain.QuarantineEnvelopeUnproven {
		why = domain.QuarantineAmbiguous
	}
	return i.quarantine(ctx, connectionID, m, nil, why)
}

// Receive takes one message of a connection. It is safe to call again.
func (i *Inbound) Receive(ctx context.Context, connectionID string, m domain.InboundMessage) error {
	if m.Provenance != domain.EnvelopeVerified {
		m.Provenance, m.EnvelopeRecipients = domain.AmbiguousUnproven, nil
	}
	if m.Unreadable || overLimit(m) {
		// Only that it was here is kept.
		return i.unproven(ctx, connectionID, m, domain.QuarantineLimit)
	}
	if len(m.EnvelopeRecipients) == 0 {
		return i.unproven(ctx, connectionID, m, domain.QuarantineEnvelopeUnproven)
	}
	r, err := i.route(ctx, connectionID, m.EnvelopeRecipients)
	if err != nil {
		return err
	}
	if len(r.mailboxes)+len(r.unknown)+len(r.unproven) == 0 {
		dropped(connectionID)
		return nil
	}
	for _, rest := range []struct {
		envelope []string
		why      domain.QuarantineReason
	}{{r.unproven, domain.QuarantineEnvelopeUnproven}, {r.unknown, domain.QuarantineUnknownRecipient}} {
		if len(rest.envelope) > 0 {
			if err := i.quarantine(ctx, connectionID, m, rest.envelope, rest.why); err != nil {
				return err
			}
		}
	}
	if len(r.mailboxes) == 0 {
		return nil
	}
	content, err := i.content(ctx, m)
	if err != nil {
		return err
	}
	to := make([]domain.Delivery, 0, len(r.mailboxes))
	for _, box := range r.mailboxes {
		d, err := i.delivery(ctx, connectionID, box, m, i.now())
		if err != nil {
			return err
		}
		to = append(to, d)
	}
	_, err = i.stores.Deliveries.Deliver(ctx, content, to)
	return err
}

// Import takes one message of an inbox that a person had imported, for the mailbox of
// that import alone. Whoever the message names doesn't matter, and it proves nothing.
// It is safe to call again, and fails with ErrStateConflict when the import doesn't
// hold any more.
func (i *Inbound) Import(ctx context.Context, store domain.PullStore, l domain.PullLease, m domain.InboundMessage) error {
	m.Provenance, m.EnvelopeRecipients = domain.AmbiguousUnproven, nil
	if m.Unreadable || overLimit(m) {
		return store.QuarantineImported(ctx, l, i.item(l.Connection.ID, m, domain.QuarantineLimit))
	}
	content, err := i.content(ctx, m)
	if err != nil {
		return err
	}
	b := l.Import
	box, err := i.stores.Mailboxes.Mailbox(ctx, b.MailboxID)
	if err != nil {
		return err
	}
	d, err := i.delivery(ctx, l.Connection.ID, box, m, i.now())
	if err != nil {
		return err
	}
	d.Provenance = domain.InboxImported
	d.Import = &domain.ImportProvenance{BindingID: b.ID, ConnectionID: l.Connection.ID, Protocol: b.Source.Protocol, AccountLabel: l.Connection.Name, Folder: b.Source.Folder}
	return store.DeliverImported(ctx, l, content, d)
}

func (i *Inbound) delivery(ctx context.Context, connectionID string, box domain.Mailbox, m domain.InboundMessage, received time.Time) (domain.Delivery, error) {
	d := domain.Delivery{MailboxID: box.ID, Direction: domain.Inbound, Folder: domain.FolderInbox, ReceivedAt: received, Provenance: domain.EnvelopeVerified,
		Source: domain.InboundSource{ConnectionID: connectionID, MessageID: m.ProviderMessageID}}
	if m.ThreadID != "" {
		d.ThreadKey = i.pages.thread(box.ID, m.ThreadID)
	}
	sender, _, err := domain.NormalizeAddress("from", m.Content.From.Address)
	if err != nil {
		sender = "" // nobody can have written to it
	}
	known, err := i.stores.Deliveries.Correspondence(ctx, box.ID, sender, d.ThreadKey, m.References)
	d.Important = m.Important(box.Addresses, known)
	return d, err
}

// plain takes out of a text what no text has. Only a body has lines.
func plain(s string, lines bool) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			if lines {
				return r
			}
			return ' '
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, "\uFFFD"))
}

func plainAddresses(in []domain.EmailAddress) (out []domain.EmailAddress) {
	for _, a := range in {
		out = append(out, domain.EmailAddress{Address: plain(a.Address, false), DisplayName: plain(a.DisplayName, false)})
	}
	return out
}

// store writes an object that something is going to refer to.
func (i *Inbound) store(ctx context.Context, key string, data []byte) (string, error) {
	if err := i.stores.Garbage.ExpectObject(ctx, key, i.now().Add(objectGrace)); err != nil {
		return "", err
	}
	return i.objects.Put(ctx, key, data)
}

// clean returns the content as people may see it. Its files aren't stored yet.
func (i *Inbound) clean(m domain.InboundMessage) (domain.MessageContent, error) {
	c := m.Content
	c.From = plainAddresses([]domain.EmailAddress{c.From})[0]
	c.ReplyTo, c.To, c.Cc = plainAddresses(c.ReplyTo), plainAddresses(c.To), plainAddresses(c.Cc)
	c.Subject, c.BodyText, c.MessageID = plain(c.Subject, false), plain(c.BodyText, true), plain(c.MessageID, false)
	c.SPF, c.DKIM, c.DMARC = plain(c.SPF, false), plain(c.DKIM, false), plain(c.DMARC, false)
	c.Blocks, c.Attachments, c.BodyHTML, c.HasHTML = nil, nil, "", m.HTML != ""
	if c.HasHTML {
		text, blocks := i.html.ReadHTML(m.HTML)
		if c.BodyText == "" {
			c.BodyText = plain(text, true)
		}
		var err error
		if c.Blocks, err = domain.EncodeBlocks(blocks); err != nil {
			return c, err
		}
	}
	for _, f := range m.Files {
		sum := sha256.Sum256(f.Data)
		o := domain.StoredObject{Filename: plain(f.Filename, false), MediaType: plain(f.MediaType, false), SizeBytes: int64(len(f.Data)), SHA256: hex.EncodeToString(sum[:])}
		c.Attachments = append(c.Attachments, o)
	}
	return c, nil
}

// content cleans the message and stores its files.
func (i *Inbound) content(ctx context.Context, m domain.InboundMessage) (domain.MessageContent, error) {
	c, err := i.clean(m)
	if err != nil {
		return c, err
	}
	for n := range c.Attachments {
		o := &c.Attachments[n]
		o.ObjectKey = objectKey(o.SHA256)
		if o.ObjectVersion, err = i.store(ctx, o.ObjectKey, m.Files[n].Data); err != nil {
			return c, err
		}
	}
	return c, nil
}

// ---- Quarantine

// item is a message in quarantine, without its content.
func (i *Inbound) item(connectionID string, m domain.InboundMessage, why domain.QuarantineReason) domain.QuarantinedItem {
	now := i.now()
	return domain.QuarantinedItem{ConnectionID: connectionID, ProviderMessageID: m.ProviderMessageID, Reason: why, ReceivedAt: now, SizeBytes: m.SizeBytes,
		ClaimedRecipients: int32(min(len(m.Content.To)+len(m.Content.Cc), 1<<20)), RetentionExpiresAt: now.Add(quarantineLifetime)} //nolint:gosec // was bounded
}

func summary(m domain.InboundMessage) *domain.QuarantineSummary {
	return &domain.QuarantineSummary{From: plainAddresses([]domain.EmailAddress{m.Content.From})[0], To: plainAddresses(m.Content.To), Subject: plain(m.Content.Subject, false)}
}

// quarantine keeps a message, with the part of its envelope that is still open.
// One over a limit is only counted.
func (i *Inbound) quarantine(ctx context.Context, connectionID string, m domain.InboundMessage, envelope []string, why domain.QuarantineReason) error {
	item := i.item(connectionID, m, why)
	if why != domain.QuarantineLimit {
		m.EnvelopeRecipients = envelope
		data, err := json.Marshal(m)
		if err != nil {
			return err
		}
		item.Summary = summary(m)
		item.ObjectKey, item.StoredBytes = "quarantine/"+rand.Text(), int64(len(data))
		if _, err := i.store(ctx, item.ObjectKey, data); err != nil {
			return err
		}
	}
	_, err := i.stores.Quarantine.Quarantine(ctx, item)
	return err
}

// open reads the stored message of an item.
func (i *Inbound) open(ctx context.Context, item domain.QuarantinedItem) (m domain.InboundMessage, err error) {
	f, err := i.objects.Open(ctx, item.ObjectKey, "")
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return m, errors.New("the stored message of a quarantined item is missing")
		}
		return m, err
	}
	err = json.NewDecoder(io.LimitReader(f, item.StoredBytes)).Decode(&m)
	if err = errors.Join(err, f.Close()); err != nil {
		return m, fmt.Errorf("read a quarantined message: %w", err)
	}
	return m, nil
}

// Quarantined lists the items, with who and what they claim to be from and about.
func (i *Inbound) Quarantined(ctx context.Context, by domain.Caller, r PageRequest) ([]domain.QuarantinedItem, string, error) {
	if _, err := i.access.need(ctx, by, domain.PermQuarantineManage); err != nil {
		return nil, "", err
	}
	return page(i.pages, i.pages.bind(by, "quarantine", r.Size), r, func(q domain.QuarantinedItem) string { return q.ID },
		func(p domain.Page) ([]domain.QuarantinedItem, error) {
			items, err := i.stores.Quarantine.QuarantinedItems(ctx, p)
			for n := range items {
				i.summarize(ctx, &items[n])
			}
			return items, err
		})
}

// summarize reads the summary of an item from before it was stored with it. The list
// has the item without one too, so that it can still be discarded.
func (i *Inbound) summarize(ctx context.Context, item *domain.QuarantinedItem) {
	if item.Summary != nil || item.ObjectKey == "" {
		return
	}
	m, err := i.open(ctx, *item)
	if err != nil {
		slog.Warn("can't read a quarantined message", "quarantine_id", item.ID, "error", err)
		return
	}
	item.Summary = summary(m)
}

// QuarantinedMessage is an item with its content.
type QuarantinedMessage struct {
	Item    domain.QuarantinedItem
	Content domain.MessageContent
	// Claimed are the addresses in To and Cc, as ClaimedRecipients counts them.
	Claimed []string
}

// QuarantinedMessage returns an item with its content, of which one over a limit has
// none.
func (i *Inbound) QuarantinedMessage(ctx context.Context, by domain.Caller, id string) (out QuarantinedMessage, err error) {
	if _, err := i.access.need(ctx, by, domain.PermQuarantineManage); err != nil {
		return out, err
	}
	if out.Item, err = i.stores.Quarantine.QuarantinedItem(ctx, id); err != nil || out.Item.ObjectKey == "" {
		return out, err
	}
	m, err := i.open(ctx, out.Item)
	if err != nil {
		return out, err
	}
	out.Item.Summary = summary(m)
	if out.Content, err = i.clean(m); err != nil {
		return out, err
	}
	for _, a := range slices.Concat(out.Content.To, out.Content.Cc) {
		out.Claimed = append(out.Claimed, a.Address)
	}
	return out, nil
}

// Discard removes an item for good.
func (i *Inbound) Discard(ctx context.Context, by domain.Caller, id string, expected int64) error {
	if _, err := i.access.need(ctx, by, domain.PermQuarantineManage); err != nil {
		return err
	}
	return i.stores.Quarantine.DeleteQuarantined(ctx, id, expected)
}

// ReprocessOutcome is what became of an item.
type ReprocessOutcome string

// The outcomes.
const (
	Reprocessed     ReprocessOutcome = "REPROCESSED"
	StillUnroutable ReprocessOutcome = "STILL_UNROUTABLE"
	Rejected        ReprocessOutcome = "REJECTED"
)

// Reprocess routes an item again. It says nothing of where the mail went, nor
// why it didn't.
func (i *Inbound) Reprocess(ctx context.Context, by domain.Caller, id string, expected int64, key string) (ReprocessOutcome, error) {
	return i.take(ctx, by, id, "", expected, key)
}

// Release delivers an item into the mailbox that the caller chose, which they have to
// be able to read. They decide, so nothing about its envelope has to be proven.
func (i *Inbound) Release(ctx context.Context, by domain.Caller, id, mailboxID string, expected int64, key string) (ReprocessOutcome, error) {
	if mailboxID == "" {
		return "", domain.Invalid("target_mailbox_id", "it is required")
	}
	return i.take(ctx, by, id, mailboxID, expected, key)
}

// target returns a mailbox that the caller may read. One that they may not even manage
// is ErrNotFound, as if it didn't exist.
func (i *Inbound) target(ctx context.Context, by domain.Caller, access domain.Access, id string) (domain.Mailbox, error) {
	m, err := i.stores.Mailboxes.Mailbox(ctx, id)
	if err != nil {
		return m, err
	}
	switch r := access.Rights(by, &m); {
	case r.Read:
		return m, nil
	case r.Manage:
		return m, domain.ErrPermissionDenied
	}
	return m, domain.ErrNotFound
}

// take gets an item out of quarantine: into the mailbox that was chosen or, without
// one, the one that its envelope proves.
func (i *Inbound) take(ctx context.Context, by domain.Caller, id, chosen string, expected int64, key string) (ReprocessOutcome, error) {
	access, err := i.access.need(ctx, by, domain.PermQuarantineManage)
	if err != nil {
		return "", err
	}
	if err := domain.CheckIdempotencyKey(key); err != nil {
		return "", err
	}
	record := domain.IdempotencyRecord{Scope: strings.Join([]string{"reprocess", string(by.Kind), strconv.Quote(by.Issuer), strconv.Quote(by.ID), id}, " "),
		Key: key, RequestHash: fmt.Sprint(expected)}
	var to domain.Mailbox
	if chosen != "" {
		// Before a recorded answer too: the right can be gone since.
		if to, err = i.target(ctx, by, access, chosen); err != nil {
			return "", err
		}
		record.RequestHash += " " + strconv.Quote(chosen)
	}
	if known, repeat, err := i.stores.Requests.Recorded(ctx, record); err != nil || repeat {
		return ReprocessOutcome(known.ResultID), err
	}
	item, err := i.stores.Quarantine.QuarantinedItem(ctx, id)
	if err != nil {
		return "", err
	}
	if err := domain.CheckRevision(expected, item.Revision); err != nil {
		return "", err
	}
	outcome, message := Rejected, domain.InboundMessage{}
	if item.Reason != domain.QuarantineLimit { // of which there is no content
		if message, err = i.open(ctx, item); err != nil {
			return "", err
		}
		if outcome = Reprocessed; chosen == "" {
			if outcome, to, err = i.destination(ctx, by, access, item, message); err != nil {
				return "", err
			}
		}
	}
	record.ResultID = string(outcome)
	if outcome == Reprocessed {
		content, err := i.content(ctx, message)
		if err != nil {
			return "", err
		}
		d, err := i.delivery(ctx, item.ConnectionID, to, message, item.ReceivedAt)
		if err != nil {
			return "", err
		}
		if chosen != "" {
			d.Provenance = "" // a decision proves nothing
		}
		err = i.stores.Quarantine.ReleaseQuarantined(ctx, id, expected, content, d, record)
		return outcome, err
	}
	known, _, err := i.stores.Requests.Record(ctx, record)
	return ReprocessOutcome(known.ResultID), err
}

// destination finds the one human mailbox that the envelope proves and that the
// caller may read. Anything else is the same to the caller.
func (i *Inbound) destination(ctx context.Context, by domain.Caller, access domain.Access, item domain.QuarantinedItem, m domain.InboundMessage) (o ReprocessOutcome, to domain.Mailbox, err error) {
	if m.Provenance != domain.EnvelopeVerified {
		return StillUnroutable, to, nil
	}
	r, err := i.route(ctx, item.ConnectionID, m.EnvelopeRecipients)
	if err != nil {
		return "", to, err
	}
	if len(r.mailboxes) != 1 || len(r.unknown)+len(r.unproven) > 0 {
		return StillUnroutable, to, nil
	}
	to = r.mailboxes[0]
	if to.Class != domain.MailboxHuman || !access.Rights(by, &to).Read {
		return StillUnroutable, domain.Mailbox{}, nil
	}
	return Reprocessed, to, nil
}
