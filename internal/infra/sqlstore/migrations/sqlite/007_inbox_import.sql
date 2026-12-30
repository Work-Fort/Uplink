-- SPDX-License-Identifier: Apache-2.0
-- +goose Up
-- A person's decision that the whole inbox of a connection goes to one mailbox. Rows
-- stay when the connection or the mailbox is deleted.
CREATE TABLE inbox_import_bindings (
    id TEXT PRIMARY KEY,
    connection_id TEXT NOT NULL,
    mailbox_id TEXT NOT NULL,
    mailbox_class TEXT NOT NULL,
    state TEXT NOT NULL CHECK (state IN ('ACTIVE', 'REVOKED')),
    import_mode TEXT NOT NULL CHECK (import_mode IN ('NEW_ONLY', 'INCLUDE_EXISTING')),
    protocol TEXT NOT NULL CHECK (protocol IN ('IMAP', 'POP3')),
    host TEXT NOT NULL,
    port INTEGER NOT NULL,
    username TEXT NOT NULL,
    folder TEXT NOT NULL,
    account_fingerprint TEXT NOT NULL,
    revision BIGINT NOT NULL, -- goes up over all bindings of the connection
    consent_digest TEXT NOT NULL,
    policy_revision BIGINT NOT NULL,
    bundles_version TEXT NOT NULL,
    authorized_by_kind TEXT NOT NULL CHECK (authorized_by_kind = 'user'),
    authorized_by_id TEXT NOT NULL,
    authorized_by_issuer TEXT NOT NULL,
    authorized_at BIGINT NOT NULL,
    revoked_by_kind TEXT NOT NULL,
    revoked_by_id TEXT NOT NULL,
    revoked_by_issuer TEXT NOT NULL,
    revoked_at BIGINT NOT NULL,
    revocation_reason TEXT NOT NULL,
    created_at BIGINT NOT NULL,
    updated_at BIGINT NOT NULL,
    UNIQUE (connection_id, revision),
    CHECK ((state = 'REVOKED') = (revocation_reason <> ''))
);
CREATE UNIQUE INDEX inbox_import_active ON inbox_import_bindings (connection_id) WHERE state = 'ACTIVE';

-- Every change of a binding. Nothing changes or removes a row.
CREATE TABLE inbox_import_audit (
    id TEXT PRIMARY KEY,
    binding_id TEXT NOT NULL,
    connection_id TEXT NOT NULL,
    mailbox_id TEXT NOT NULL,
    action TEXT NOT NULL CHECK (action IN ('ENABLED', 'REVOKED')),
    reason TEXT NOT NULL, -- of REVOKED
    revision BIGINT NOT NULL,
    actor_kind TEXT NOT NULL, -- '' when Uplink did it
    actor_id TEXT NOT NULL,
    actor_issuer TEXT NOT NULL,
    import_mode TEXT NOT NULL,
    protocol TEXT NOT NULL,
    folder TEXT NOT NULL,
    account_fingerprint TEXT NOT NULL,
    consent_digest TEXT NOT NULL,
    occurred_at BIGINT NOT NULL
);
CREATE INDEX inbox_import_audit_connection ON inbox_import_audit (connection_id, id);

-- Why inbound mail is in its mailbox. Until now only a proven envelope got it there.
ALTER TABLE deliveries ADD COLUMN inbound_provenance TEXT NOT NULL DEFAULT '';
ALTER TABLE deliveries ADD COLUMN import_binding_id TEXT NOT NULL DEFAULT '';
ALTER TABLE deliveries ADD COLUMN import_connection_id TEXT NOT NULL DEFAULT '';
ALTER TABLE deliveries ADD COLUMN import_protocol TEXT NOT NULL DEFAULT '';
ALTER TABLE deliveries ADD COLUMN import_account_label TEXT NOT NULL DEFAULT '';
ALTER TABLE deliveries ADD COLUMN import_folder TEXT NOT NULL DEFAULT '';
UPDATE deliveries SET inbound_provenance = 'ENVELOPE_VERIFIED' WHERE direction = 'INBOUND';
