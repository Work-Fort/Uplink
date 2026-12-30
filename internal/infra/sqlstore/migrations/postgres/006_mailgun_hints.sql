-- SPDX-License-Identifier: Apache-2.0
-- +goose Up
-- Signed tokens of webhooks whose body isn't signed. The key can belong to several
-- connections, so each token counts once for the key.
CREATE TABLE webhook_tokens (
    key_fingerprint TEXT COLLATE "C" NOT NULL, -- SHA-256 of the signing key
    token TEXT COLLATE "C" NOT NULL,
    claimed_at BIGINT NOT NULL,
    PRIMARY KEY (key_fingerprint, token)
);

-- Events that the API of a provider confirmed and that were applied. An ID from a
-- webhook alone never gets here.
CREATE TABLE confirmed_events (
    connection_id TEXT COLLATE "C" NOT NULL,
    event_id TEXT COLLATE "C" NOT NULL,
    confirmed_at BIGINT NOT NULL,
    PRIMARY KEY (connection_id, event_id)
);
