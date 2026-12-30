-- SPDX-License-Identifier: Apache-2.0
-- +goose Up
-- Times are milliseconds since 1970 (UTC), 0 when there is none.
CREATE TABLE meta (
    key TEXT PRIMARY KEY,
    value TEXT NOT NULL
);

CREATE TABLE provider_connections (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    adapter TEXT NOT NULL,
    credential_ref TEXT NOT NULL,
    enabled BOOLEAN NOT NULL,
    daily_cap BIGINT,
    monthly_cap BIGINT,
    throttled_until BIGINT NOT NULL DEFAULT 0,
    revision BIGINT NOT NULL,
    created_at BIGINT NOT NULL,
    updated_at BIGINT NOT NULL
);

-- A proof holds only while it equals the domain, connection and binding revision.
CREATE TABLE domains (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    out_connection_id TEXT REFERENCES provider_connections (id),
    out_status TEXT NOT NULL,
    out_records TEXT NOT NULL,
    out_checked_at BIGINT NOT NULL,
    out_revision BIGINT NOT NULL,
    out_proof_domain TEXT NOT NULL,
    out_proof_connection_id TEXT NOT NULL,
    out_proof_revision BIGINT NOT NULL,
    out_proven_at BIGINT NOT NULL,
    in_connection_id TEXT REFERENCES provider_connections (id),
    in_status TEXT NOT NULL,
    in_records TEXT NOT NULL,
    in_checked_at BIGINT NOT NULL,
    in_revision BIGINT NOT NULL,
    in_proof_domain TEXT NOT NULL,
    in_proof_connection_id TEXT NOT NULL,
    in_proof_revision BIGINT NOT NULL,
    in_proven_at BIGINT NOT NULL,
    in_envelope_proven BOOLEAN NOT NULL,
    revision BIGINT NOT NULL,
    created_at BIGINT NOT NULL,
    updated_at BIGINT NOT NULL
);
CREATE INDEX domains_out_connection ON domains (out_connection_id);
CREATE INDEX domains_in_connection ON domains (in_connection_id);

CREATE TABLE mailboxes (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    class TEXT NOT NULL CHECK (class IN ('HUMAN', 'AGENT')),
    sensitive BOOLEAN NOT NULL,
    assigned_agent_id TEXT NOT NULL,
    daily_cap BIGINT,
    hourly_cap BIGINT,
    max_per_message INTEGER,
    allowed_recipients TEXT NOT NULL,
    allowed_domains TEXT NOT NULL,
    revision BIGINT NOT NULL,
    created_at BIGINT NOT NULL,
    updated_at BIGINT NOT NULL,
    CHECK ((class = 'AGENT') = (assigned_agent_id <> '')),
    CHECK (class = 'HUMAN' OR NOT sensitive)
);

CREATE TABLE mailbox_addresses (
    address TEXT PRIMARY KEY,
    mailbox_id TEXT NOT NULL REFERENCES mailboxes (id),
    domain_id TEXT NOT NULL REFERENCES domains (id),
    position INTEGER NOT NULL
);
CREATE INDEX mailbox_addresses_mailbox ON mailbox_addresses (mailbox_id);
CREATE INDEX mailbox_addresses_domain ON mailbox_addresses (domain_id);

CREATE TABLE sender_identities (
    id TEXT PRIMARY KEY,
    domain_id TEXT NOT NULL REFERENCES domains (id),
    address TEXT NOT NULL UNIQUE,
    display_name TEXT NOT NULL,
    reply_to_address TEXT NOT NULL,
    mailbox_id TEXT NOT NULL REFERENCES mailboxes (id),
    enabled BOOLEAN NOT NULL,
    revision BIGINT NOT NULL
);
CREATE INDEX sender_identities_mailbox ON sender_identities (mailbox_id, id);
CREATE INDEX sender_identities_domain ON sender_identities (domain_id);

CREATE TABLE suppressions (
    id TEXT PRIMARY KEY,
    address TEXT NOT NULL UNIQUE,
    reason TEXT NOT NULL,
    created_at BIGINT NOT NULL,
    expires_at BIGINT NOT NULL
);

-- Recipients that were sent to, those reserved by queued submissions included.
CREATE TABLE quota_usage (
    owner TEXT NOT NULL,
    period TEXT NOT NULL CHECK (period IN ('hour', 'day', 'month')),
    starts_at BIGINT NOT NULL,
    used BIGINT NOT NULL,
    PRIMARY KEY (owner, period, starts_at)
);

CREATE TABLE message_contents (
    id TEXT PRIMARY KEY,
    from_address TEXT NOT NULL,
    reply_to TEXT NOT NULL,
    to_addresses TEXT NOT NULL,
    cc_addresses TEXT NOT NULL,
    subject TEXT NOT NULL,
    body_text TEXT NOT NULL,
    body_blocks TEXT NOT NULL,
    has_html BOOLEAN NOT NULL,
    spf TEXT NOT NULL,
    dkim TEXT NOT NULL,
    dmarc TEXT NOT NULL,
    sent_at BIGINT NOT NULL,
    created_at BIGINT NOT NULL
);

-- What the message says never changes.
-- +goose StatementBegin
CREATE TRIGGER message_contents_immutable BEFORE UPDATE ON message_contents
BEGIN
    SELECT RAISE(ABORT, 'message contents never change');
END;
-- +goose StatementEnd

CREATE TABLE deliveries (
    id TEXT PRIMARY KEY,
    mailbox_id TEXT NOT NULL REFERENCES mailboxes (id),
    content_id TEXT NOT NULL REFERENCES message_contents (id),
    thread_key TEXT NOT NULL,
    direction TEXT NOT NULL,
    folder TEXT NOT NULL,
    is_read BOOLEAN NOT NULL,
    is_starred BOOLEAN NOT NULL,
    labels TEXT NOT NULL,
    bcc_addresses TEXT NOT NULL,
    submission_id TEXT NOT NULL,
    received_at BIGINT NOT NULL,
    revision BIGINT NOT NULL,
    CHECK (direction = 'OUTBOUND' OR (bcc_addresses = '[]' AND submission_id = ''))
);
CREATE INDEX deliveries_mailbox ON deliveries (mailbox_id, folder, id);
CREATE INDEX deliveries_content ON deliveries (content_id);

-- Files of deliveries and drafts. owner_id is the ID of either.
CREATE TABLE attachments (
    id TEXT PRIMARY KEY,
    owner_id TEXT NOT NULL,
    position INTEGER NOT NULL,
    object_key TEXT NOT NULL,
    object_version TEXT NOT NULL,
    filename TEXT NOT NULL,
    media_type TEXT NOT NULL,
    size_bytes BIGINT NOT NULL,
    sha256 TEXT NOT NULL,
    removed BOOLEAN NOT NULL,
    UNIQUE (owner_id, position)
);

CREATE TABLE drafts (
    id TEXT PRIMARY KEY,
    mailbox_id TEXT NOT NULL REFERENCES mailboxes (id),
    author_kind TEXT NOT NULL,
    author_id TEXT NOT NULL,
    author_issuer TEXT NOT NULL,
    sender_identity_id TEXT NOT NULL,
    reply_to TEXT NOT NULL,
    to_addresses TEXT NOT NULL,
    cc_addresses TEXT NOT NULL,
    bcc_addresses TEXT NOT NULL,
    subject TEXT NOT NULL,
    body_text TEXT NOT NULL,
    in_reply_to TEXT NOT NULL,
    status TEXT NOT NULL,
    revision BIGINT NOT NULL,
    created_at BIGINT NOT NULL,
    updated_at BIGINT NOT NULL
);
CREATE INDEX drafts_mailbox ON drafts (mailbox_id, updated_at);
CREATE INDEX drafts_sender ON drafts (sender_identity_id);

CREATE TABLE upload_intents (
    attachment_id TEXT PRIMARY KEY,
    mailbox_id TEXT NOT NULL,
    draft_id TEXT NOT NULL REFERENCES drafts (id) ON DELETE CASCADE,
    draft_revision BIGINT NOT NULL,
    finalized_revision BIGINT NOT NULL,
    caller_kind TEXT NOT NULL,
    caller_id TEXT NOT NULL,
    caller_issuer TEXT NOT NULL,
    object_key TEXT NOT NULL UNIQUE,
    filename TEXT NOT NULL,
    media_type TEXT NOT NULL,
    size_bytes BIGINT NOT NULL,
    sha256 TEXT NOT NULL,
    expires_at BIGINT NOT NULL
);
CREATE INDEX upload_intents_draft ON upload_intents (draft_id);

CREATE TABLE submissions (
    id TEXT PRIMARY KEY,
    mailbox_id TEXT NOT NULL REFERENCES mailboxes (id),
    draft_id TEXT NOT NULL UNIQUE,
    sender_identity_id TEXT NOT NULL,
    connection_id TEXT NOT NULL,
    submitted_kind TEXT NOT NULL,
    submitted_id TEXT NOT NULL,
    submitted_issuer TEXT NOT NULL,
    approved_kind TEXT NOT NULL,
    approved_id TEXT NOT NULL,
    approved_issuer TEXT NOT NULL,
    snapshot_hash TEXT NOT NULL,
    state TEXT NOT NULL,
    failure_reason TEXT NOT NULL,
    retry_after BIGINT NOT NULL,
    delivery_id TEXT NOT NULL,
    revision BIGINT NOT NULL,
    created_at BIGINT NOT NULL,
    updated_at BIGINT NOT NULL
);
CREATE INDEX submissions_mailbox ON submissions (mailbox_id, id);

CREATE TABLE submission_recipients (
    submission_id TEXT NOT NULL REFERENCES submissions (id),
    address TEXT NOT NULL,
    header_kind TEXT NOT NULL,
    position INTEGER NOT NULL,
    state TEXT NOT NULL,
    failure_reason TEXT NOT NULL,
    updated_at BIGINT NOT NULL,
    PRIMARY KEY (submission_id, address)
);

CREATE TABLE outbox (
    submission_id TEXT PRIMARY KEY REFERENCES submissions (id),
    attempts INTEGER NOT NULL,
    not_before BIGINT NOT NULL,
    leased_until BIGINT NOT NULL
);
CREATE INDEX outbox_due ON outbox (not_before, leased_until);

CREATE TABLE quarantine (
    id TEXT PRIMARY KEY,
    connection_id TEXT NOT NULL,
    reason TEXT NOT NULL,
    object_key TEXT NOT NULL,
    received_at BIGINT NOT NULL,
    size_bytes BIGINT NOT NULL,
    claimed_recipients INTEGER NOT NULL,
    retention_expires_at BIGINT NOT NULL,
    revision BIGINT NOT NULL
);

-- IDs, kinds and revisions only.
CREATE TABLE events (
    sequence INTEGER PRIMARY KEY AUTOINCREMENT,
    mailbox_id TEXT NOT NULL,
    kind TEXT NOT NULL,
    resource_id TEXT NOT NULL,
    revision BIGINT NOT NULL,
    occurred_at BIGINT NOT NULL
);
CREATE INDEX events_mailbox ON events (mailbox_id, sequence);

CREATE TABLE policy_revisions (
    revision BIGINT PRIMARY KEY,
    sha256 TEXT NOT NULL,
    created_by TEXT NOT NULL,
    note TEXT NOT NULL,
    created_at BIGINT NOT NULL,
    rolled_back_from BIGINT,
    hujson TEXT NOT NULL
);

CREATE TABLE idempotency_records (
    scope TEXT NOT NULL,
    key TEXT NOT NULL,
    request_hash TEXT NOT NULL,
    result_id TEXT NOT NULL,
    created_at BIGINT NOT NULL,
    PRIMARY KEY (scope, key)
);
