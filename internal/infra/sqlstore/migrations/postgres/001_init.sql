-- SPDX-License-Identifier: Apache-2.0
-- +goose Up
-- Text is compared byte by byte, as in SQLite. Times are milliseconds since 1970 (UTC), 0 when there is none.
CREATE TABLE meta (
    key TEXT COLLATE "C" PRIMARY KEY,
    value TEXT COLLATE "C" NOT NULL
);

CREATE TABLE provider_connections (
    id TEXT COLLATE "C" PRIMARY KEY,
    name TEXT COLLATE "C" NOT NULL,
    adapter TEXT COLLATE "C" NOT NULL,
    credential_ref TEXT COLLATE "C" NOT NULL,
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
    id TEXT COLLATE "C" PRIMARY KEY,
    name TEXT COLLATE "C" NOT NULL UNIQUE,
    out_connection_id TEXT COLLATE "C" REFERENCES provider_connections (id),
    out_status TEXT COLLATE "C" NOT NULL,
    out_records TEXT COLLATE "C" NOT NULL,
    out_checked_at BIGINT NOT NULL,
    out_revision BIGINT NOT NULL,
    out_proof_domain TEXT COLLATE "C" NOT NULL,
    out_proof_connection_id TEXT COLLATE "C" NOT NULL,
    out_proof_revision BIGINT NOT NULL,
    out_proven_at BIGINT NOT NULL,
    in_connection_id TEXT COLLATE "C" REFERENCES provider_connections (id),
    in_status TEXT COLLATE "C" NOT NULL,
    in_records TEXT COLLATE "C" NOT NULL,
    in_checked_at BIGINT NOT NULL,
    in_revision BIGINT NOT NULL,
    in_proof_domain TEXT COLLATE "C" NOT NULL,
    in_proof_connection_id TEXT COLLATE "C" NOT NULL,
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
    id TEXT COLLATE "C" PRIMARY KEY,
    name TEXT COLLATE "C" NOT NULL,
    class TEXT COLLATE "C" NOT NULL CHECK (class IN ('HUMAN', 'AGENT')),
    sensitive BOOLEAN NOT NULL,
    assigned_agent_id TEXT COLLATE "C" NOT NULL,
    daily_cap BIGINT,
    hourly_cap BIGINT,
    max_per_message INTEGER,
    allowed_recipients TEXT COLLATE "C" NOT NULL,
    allowed_domains TEXT COLLATE "C" NOT NULL,
    revision BIGINT NOT NULL,
    created_at BIGINT NOT NULL,
    updated_at BIGINT NOT NULL,
    CHECK ((class = 'AGENT') = (assigned_agent_id <> '')),
    CHECK (class = 'HUMAN' OR NOT sensitive)
);

CREATE TABLE mailbox_addresses (
    address TEXT COLLATE "C" PRIMARY KEY,
    mailbox_id TEXT COLLATE "C" NOT NULL REFERENCES mailboxes (id),
    domain_id TEXT COLLATE "C" NOT NULL REFERENCES domains (id),
    position INTEGER NOT NULL
);
CREATE INDEX mailbox_addresses_mailbox ON mailbox_addresses (mailbox_id);
CREATE INDEX mailbox_addresses_domain ON mailbox_addresses (domain_id);

CREATE TABLE sender_identities (
    id TEXT COLLATE "C" PRIMARY KEY,
    domain_id TEXT COLLATE "C" NOT NULL REFERENCES domains (id),
    address TEXT COLLATE "C" NOT NULL UNIQUE,
    display_name TEXT COLLATE "C" NOT NULL,
    reply_to_address TEXT COLLATE "C" NOT NULL,
    mailbox_id TEXT COLLATE "C" NOT NULL REFERENCES mailboxes (id),
    enabled BOOLEAN NOT NULL,
    revision BIGINT NOT NULL
);
CREATE INDEX sender_identities_mailbox ON sender_identities (mailbox_id, id);
CREATE INDEX sender_identities_domain ON sender_identities (domain_id);

CREATE TABLE suppressions (
    id TEXT COLLATE "C" PRIMARY KEY,
    address TEXT COLLATE "C" NOT NULL UNIQUE,
    reason TEXT COLLATE "C" NOT NULL,
    created_at BIGINT NOT NULL,
    expires_at BIGINT NOT NULL
);

-- Recipients that were sent to, those reserved by queued submissions included.
CREATE TABLE quota_usage (
    owner TEXT COLLATE "C" NOT NULL,
    period TEXT COLLATE "C" NOT NULL CHECK (period IN ('hour', 'day', 'month')),
    starts_at BIGINT NOT NULL,
    used BIGINT NOT NULL,
    PRIMARY KEY (owner, period, starts_at)
);

CREATE TABLE message_contents (
    id TEXT COLLATE "C" PRIMARY KEY,
    from_address TEXT COLLATE "C" NOT NULL,
    reply_to TEXT COLLATE "C" NOT NULL,
    to_addresses TEXT COLLATE "C" NOT NULL,
    cc_addresses TEXT COLLATE "C" NOT NULL,
    subject TEXT COLLATE "C" NOT NULL,
    body_text TEXT COLLATE "C" NOT NULL,
    body_blocks TEXT COLLATE "C" NOT NULL,
    has_html BOOLEAN NOT NULL,
    spf TEXT COLLATE "C" NOT NULL,
    dkim TEXT COLLATE "C" NOT NULL,
    dmarc TEXT COLLATE "C" NOT NULL,
    sent_at BIGINT NOT NULL,
    created_at BIGINT NOT NULL
);

-- What the message says never changes.
-- +goose StatementBegin
CREATE FUNCTION refuse_content_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'message contents never change';
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER message_contents_immutable BEFORE UPDATE ON message_contents
    FOR EACH ROW EXECUTE FUNCTION refuse_content_change();

CREATE TABLE deliveries (
    id TEXT COLLATE "C" PRIMARY KEY,
    mailbox_id TEXT COLLATE "C" NOT NULL REFERENCES mailboxes (id),
    content_id TEXT COLLATE "C" NOT NULL REFERENCES message_contents (id),
    thread_key TEXT COLLATE "C" NOT NULL,
    direction TEXT COLLATE "C" NOT NULL,
    folder TEXT COLLATE "C" NOT NULL,
    is_read BOOLEAN NOT NULL,
    is_starred BOOLEAN NOT NULL,
    labels TEXT COLLATE "C" NOT NULL,
    bcc_addresses TEXT COLLATE "C" NOT NULL,
    submission_id TEXT COLLATE "C" NOT NULL,
    received_at BIGINT NOT NULL,
    revision BIGINT NOT NULL,
    CHECK (direction = 'OUTBOUND' OR (bcc_addresses = '[]' AND submission_id = ''))
);
CREATE INDEX deliveries_mailbox ON deliveries (mailbox_id, folder, id);
CREATE INDEX deliveries_content ON deliveries (content_id);

-- Files of deliveries and drafts. owner_id is the ID of either.
CREATE TABLE attachments (
    id TEXT COLLATE "C" PRIMARY KEY,
    owner_id TEXT COLLATE "C" NOT NULL,
    position INTEGER NOT NULL,
    object_key TEXT COLLATE "C" NOT NULL,
    object_version TEXT COLLATE "C" NOT NULL,
    filename TEXT COLLATE "C" NOT NULL,
    media_type TEXT COLLATE "C" NOT NULL,
    size_bytes BIGINT NOT NULL,
    sha256 TEXT COLLATE "C" NOT NULL,
    removed BOOLEAN NOT NULL,
    UNIQUE (owner_id, position)
);

CREATE TABLE drafts (
    id TEXT COLLATE "C" PRIMARY KEY,
    mailbox_id TEXT COLLATE "C" NOT NULL REFERENCES mailboxes (id),
    author_kind TEXT COLLATE "C" NOT NULL,
    author_id TEXT COLLATE "C" NOT NULL,
    author_issuer TEXT COLLATE "C" NOT NULL,
    sender_identity_id TEXT COLLATE "C" NOT NULL,
    reply_to TEXT COLLATE "C" NOT NULL,
    to_addresses TEXT COLLATE "C" NOT NULL,
    cc_addresses TEXT COLLATE "C" NOT NULL,
    bcc_addresses TEXT COLLATE "C" NOT NULL,
    subject TEXT COLLATE "C" NOT NULL,
    body_text TEXT COLLATE "C" NOT NULL,
    in_reply_to TEXT COLLATE "C" NOT NULL,
    status TEXT COLLATE "C" NOT NULL,
    revision BIGINT NOT NULL,
    created_at BIGINT NOT NULL,
    updated_at BIGINT NOT NULL
);
CREATE INDEX drafts_mailbox ON drafts (mailbox_id, updated_at);
CREATE INDEX drafts_sender ON drafts (sender_identity_id);

CREATE TABLE upload_intents (
    attachment_id TEXT COLLATE "C" PRIMARY KEY,
    mailbox_id TEXT COLLATE "C" NOT NULL,
    draft_id TEXT COLLATE "C" NOT NULL REFERENCES drafts (id) ON DELETE CASCADE,
    draft_revision BIGINT NOT NULL,
    finalized_revision BIGINT NOT NULL,
    caller_kind TEXT COLLATE "C" NOT NULL,
    caller_id TEXT COLLATE "C" NOT NULL,
    caller_issuer TEXT COLLATE "C" NOT NULL,
    object_key TEXT COLLATE "C" NOT NULL UNIQUE,
    filename TEXT COLLATE "C" NOT NULL,
    media_type TEXT COLLATE "C" NOT NULL,
    size_bytes BIGINT NOT NULL,
    sha256 TEXT COLLATE "C" NOT NULL,
    expires_at BIGINT NOT NULL
);
CREATE INDEX upload_intents_draft ON upload_intents (draft_id);

CREATE TABLE submissions (
    id TEXT COLLATE "C" PRIMARY KEY,
    mailbox_id TEXT COLLATE "C" NOT NULL REFERENCES mailboxes (id),
    draft_id TEXT COLLATE "C" NOT NULL UNIQUE,
    sender_identity_id TEXT COLLATE "C" NOT NULL,
    connection_id TEXT COLLATE "C" NOT NULL,
    submitted_kind TEXT COLLATE "C" NOT NULL,
    submitted_id TEXT COLLATE "C" NOT NULL,
    submitted_issuer TEXT COLLATE "C" NOT NULL,
    approved_kind TEXT COLLATE "C" NOT NULL,
    approved_id TEXT COLLATE "C" NOT NULL,
    approved_issuer TEXT COLLATE "C" NOT NULL,
    snapshot_hash TEXT COLLATE "C" NOT NULL,
    state TEXT COLLATE "C" NOT NULL,
    failure_reason TEXT COLLATE "C" NOT NULL,
    retry_after BIGINT NOT NULL,
    delivery_id TEXT COLLATE "C" NOT NULL,
    revision BIGINT NOT NULL,
    created_at BIGINT NOT NULL,
    updated_at BIGINT NOT NULL
);
CREATE INDEX submissions_mailbox ON submissions (mailbox_id, id);

CREATE TABLE submission_recipients (
    submission_id TEXT COLLATE "C" NOT NULL REFERENCES submissions (id),
    address TEXT COLLATE "C" NOT NULL,
    header_kind TEXT COLLATE "C" NOT NULL,
    position INTEGER NOT NULL,
    state TEXT COLLATE "C" NOT NULL,
    failure_reason TEXT COLLATE "C" NOT NULL,
    updated_at BIGINT NOT NULL,
    PRIMARY KEY (submission_id, address)
);

CREATE TABLE outbox (
    submission_id TEXT COLLATE "C" PRIMARY KEY REFERENCES submissions (id),
    attempts INTEGER NOT NULL,
    not_before BIGINT NOT NULL,
    leased_until BIGINT NOT NULL
);
CREATE INDEX outbox_due ON outbox (not_before, leased_until);

CREATE TABLE quarantine (
    id TEXT COLLATE "C" PRIMARY KEY,
    connection_id TEXT COLLATE "C" NOT NULL,
    reason TEXT COLLATE "C" NOT NULL,
    object_key TEXT COLLATE "C" NOT NULL,
    received_at BIGINT NOT NULL,
    size_bytes BIGINT NOT NULL,
    claimed_recipients INTEGER NOT NULL,
    retention_expires_at BIGINT NOT NULL,
    revision BIGINT NOT NULL
);

-- IDs, kinds and revisions only.
CREATE TABLE events (
    sequence BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    mailbox_id TEXT COLLATE "C" NOT NULL,
    kind TEXT COLLATE "C" NOT NULL,
    resource_id TEXT COLLATE "C" NOT NULL,
    revision BIGINT NOT NULL,
    occurred_at BIGINT NOT NULL
);
CREATE INDEX events_mailbox ON events (mailbox_id, sequence);

CREATE TABLE policy_revisions (
    revision BIGINT PRIMARY KEY,
    sha256 TEXT COLLATE "C" NOT NULL,
    created_by TEXT COLLATE "C" NOT NULL,
    note TEXT COLLATE "C" NOT NULL,
    created_at BIGINT NOT NULL,
    rolled_back_from BIGINT,
    hujson TEXT COLLATE "C" NOT NULL
);

CREATE TABLE idempotency_records (
    scope TEXT COLLATE "C" NOT NULL,
    key TEXT COLLATE "C" NOT NULL,
    request_hash TEXT COLLATE "C" NOT NULL,
    result_id TEXT COLLATE "C" NOT NULL,
    created_at BIGINT NOT NULL,
    PRIMARY KEY (scope, key)
);
