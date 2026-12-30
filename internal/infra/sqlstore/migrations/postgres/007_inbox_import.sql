-- SPDX-License-Identifier: Apache-2.0
-- +goose Up
-- A person's decision that the whole inbox of a connection goes to one mailbox. Rows
-- stay when the connection or the mailbox is deleted.
CREATE TABLE inbox_import_bindings (
    id TEXT COLLATE "C" PRIMARY KEY,
    connection_id TEXT COLLATE "C" NOT NULL,
    mailbox_id TEXT COLLATE "C" NOT NULL,
    mailbox_class TEXT COLLATE "C" NOT NULL,
    state TEXT COLLATE "C" NOT NULL CHECK (state IN ('ACTIVE', 'REVOKED')),
    import_mode TEXT COLLATE "C" NOT NULL CHECK (import_mode IN ('NEW_ONLY', 'INCLUDE_EXISTING')),
    protocol TEXT COLLATE "C" NOT NULL CHECK (protocol IN ('IMAP', 'POP3')),
    host TEXT COLLATE "C" NOT NULL,
    port INTEGER NOT NULL,
    username TEXT COLLATE "C" NOT NULL,
    folder TEXT COLLATE "C" NOT NULL,
    account_fingerprint TEXT COLLATE "C" NOT NULL,
    revision BIGINT NOT NULL, -- goes up over all bindings of the connection
    consent_digest TEXT COLLATE "C" NOT NULL,
    policy_revision BIGINT NOT NULL,
    bundles_version TEXT COLLATE "C" NOT NULL,
    authorized_by_kind TEXT COLLATE "C" NOT NULL CHECK (authorized_by_kind = 'user'),
    authorized_by_id TEXT COLLATE "C" NOT NULL,
    authorized_by_issuer TEXT COLLATE "C" NOT NULL,
    authorized_at BIGINT NOT NULL,
    revoked_by_kind TEXT COLLATE "C" NOT NULL,
    revoked_by_id TEXT COLLATE "C" NOT NULL,
    revoked_by_issuer TEXT COLLATE "C" NOT NULL,
    revoked_at BIGINT NOT NULL,
    revocation_reason TEXT COLLATE "C" NOT NULL,
    created_at BIGINT NOT NULL,
    updated_at BIGINT NOT NULL,
    UNIQUE (connection_id, revision),
    CHECK ((state = 'REVOKED') = (revocation_reason <> ''))
);
CREATE UNIQUE INDEX inbox_import_active ON inbox_import_bindings (connection_id) WHERE state = 'ACTIVE';

-- Every change of a binding. Nothing changes or removes a row.
CREATE TABLE inbox_import_audit (
    id TEXT COLLATE "C" PRIMARY KEY,
    binding_id TEXT COLLATE "C" NOT NULL,
    connection_id TEXT COLLATE "C" NOT NULL,
    mailbox_id TEXT COLLATE "C" NOT NULL,
    action TEXT COLLATE "C" NOT NULL CHECK (action IN ('ENABLED', 'REVOKED')),
    reason TEXT COLLATE "C" NOT NULL, -- of REVOKED
    revision BIGINT NOT NULL,
    actor_kind TEXT COLLATE "C" NOT NULL, -- '' when Uplink did it
    actor_id TEXT COLLATE "C" NOT NULL,
    actor_issuer TEXT COLLATE "C" NOT NULL,
    import_mode TEXT COLLATE "C" NOT NULL,
    protocol TEXT COLLATE "C" NOT NULL,
    folder TEXT COLLATE "C" NOT NULL,
    account_fingerprint TEXT COLLATE "C" NOT NULL,
    consent_digest TEXT COLLATE "C" NOT NULL,
    occurred_at BIGINT NOT NULL
);
CREATE INDEX inbox_import_audit_connection ON inbox_import_audit (connection_id, id);

-- Why inbound mail is in its mailbox. Until now only a proven envelope got it there.
ALTER TABLE deliveries ADD COLUMN inbound_provenance TEXT COLLATE "C" NOT NULL DEFAULT '';
ALTER TABLE deliveries ADD COLUMN import_binding_id TEXT COLLATE "C" NOT NULL DEFAULT '';
ALTER TABLE deliveries ADD COLUMN import_connection_id TEXT COLLATE "C" NOT NULL DEFAULT '';
ALTER TABLE deliveries ADD COLUMN import_protocol TEXT COLLATE "C" NOT NULL DEFAULT '';
ALTER TABLE deliveries ADD COLUMN import_account_label TEXT COLLATE "C" NOT NULL DEFAULT '';
ALTER TABLE deliveries ADD COLUMN import_folder TEXT COLLATE "C" NOT NULL DEFAULT '';
UPDATE deliveries SET inbound_provenance = 'ENVELOPE_VERIFIED' WHERE direction = 'INBOUND';
