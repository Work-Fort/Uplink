-- SPDX-License-Identifier: Apache-2.0
-- +goose Up
-- How far each mail account was read. A position holds only for exactly this account,
-- these bindings, this folder and this epoch.
CREATE TABLE pull_checkpoints (
    connection_id TEXT NOT NULL,
    account_fingerprint TEXT NOT NULL,
    binding_revision TEXT NOT NULL, -- a hash of the domains with their binding revisions
    protocol TEXT NOT NULL,
    folder TEXT NOT NULL,
    uidvalidity_epoch TEXT NOT NULL,
    checkpoint TEXT NOT NULL,
    updated_at BIGINT NOT NULL,
    PRIMARY KEY (connection_id, account_fingerprint, binding_revision, protocol, folder, uidvalidity_epoch)
);

-- Which worker reads a connection now, and when the next one may.
CREATE TABLE pull_leases (
    connection_id TEXT PRIMARY KEY,
    token TEXT NOT NULL,
    attempts INTEGER NOT NULL,
    not_before BIGINT NOT NULL,
    leased_until BIGINT NOT NULL
);
