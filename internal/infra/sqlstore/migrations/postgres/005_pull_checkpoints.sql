-- SPDX-License-Identifier: Apache-2.0
-- +goose Up
-- How far each mail account was read. A position holds only for exactly this account,
-- these bindings, this folder and this epoch.
CREATE TABLE pull_checkpoints (
    connection_id TEXT COLLATE "C" NOT NULL,
    account_fingerprint TEXT COLLATE "C" NOT NULL,
    binding_revision TEXT COLLATE "C" NOT NULL, -- a hash of the domains with their binding revisions
    protocol TEXT COLLATE "C" NOT NULL,
    folder TEXT COLLATE "C" NOT NULL,
    uidvalidity_epoch TEXT COLLATE "C" NOT NULL,
    checkpoint TEXT COLLATE "C" NOT NULL,
    updated_at BIGINT NOT NULL,
    PRIMARY KEY (connection_id, account_fingerprint, binding_revision, protocol, folder, uidvalidity_epoch)
);

-- Which worker reads a connection now, and when the next one may.
CREATE TABLE pull_leases (
    connection_id TEXT COLLATE "C" PRIMARY KEY,
    token TEXT COLLATE "C" NOT NULL,
    attempts INTEGER NOT NULL,
    not_before BIGINT NOT NULL,
    leased_until BIGINT NOT NULL
);
