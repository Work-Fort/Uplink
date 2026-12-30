-- SPDX-License-Identifier: Apache-2.0
-- +goose Up
-- Verified events of providers. One that is done keeps only its ID, so that a
-- repeat is noticed whenever it comes.
CREATE TABLE webhook_events (
    connection_id TEXT NOT NULL,
    event_id TEXT NOT NULL,
    kind TEXT NOT NULL,
    payload TEXT NOT NULL,
    received_at BIGINT NOT NULL,
    attempts INTEGER NOT NULL,
    not_before BIGINT NOT NULL,
    leased_until BIGINT NOT NULL,
    done BOOLEAN NOT NULL,
    PRIMARY KEY (connection_id, event_id)
);
CREATE INDEX webhook_events_due ON webhook_events (done, not_before);

-- Where a message of a provider went: the ID of a mailbox, or the quarantine with
-- the reason.
CREATE TABLE inbound_receipts (
    connection_id TEXT NOT NULL,
    message_id TEXT NOT NULL,
    destination TEXT NOT NULL,
    created_at BIGINT NOT NULL,
    PRIMARY KEY (connection_id, message_id, destination)
);
