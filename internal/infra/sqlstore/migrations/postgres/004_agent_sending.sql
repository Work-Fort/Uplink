-- SPDX-License-Identifier: Apache-2.0
-- +goose Up
-- What a person lets the agent of a mailbox send without a review. A sender has at
-- most one that is ACTIVE; writes run one at a time, so the store checks that.
CREATE TABLE agent_send_authorizations (
    id TEXT COLLATE "C" PRIMARY KEY,
    mailbox_id TEXT COLLATE "C" NOT NULL REFERENCES mailboxes (id),
    agent_id TEXT COLLATE "C" NOT NULL,
    sender_identity_id TEXT COLLATE "C" NOT NULL,
    reply_to_address TEXT COLLATE "C" NOT NULL,
    recipient_mode TEXT COLLATE "C" NOT NULL,
    allowed_addresses TEXT COLLATE "C" NOT NULL,
    limit_mode TEXT COLLATE "C" NOT NULL,
    hourly_limit BIGINT,
    daily_limit BIGINT,
    message_limit INTEGER,
    state TEXT COLLATE "C" NOT NULL,
    revision BIGINT NOT NULL,
    authorized_kind TEXT COLLATE "C" NOT NULL,
    authorized_id TEXT COLLATE "C" NOT NULL,
    authorized_issuer TEXT COLLATE "C" NOT NULL,
    revoked_kind TEXT COLLATE "C" NOT NULL,
    revoked_id TEXT COLLATE "C" NOT NULL,
    revoked_issuer TEXT COLLATE "C" NOT NULL,
    created_at BIGINT NOT NULL,
    updated_at BIGINT NOT NULL,
    revoked_at BIGINT NOT NULL
);
CREATE INDEX agent_send_authorizations_mailbox ON agent_send_authorizations (mailbox_id, id);
CREATE INDEX agent_send_authorizations_sender ON agent_send_authorizations (sender_identity_id, state);

-- The authorization that an agent sent under, as it was then. Never with approved_id.
ALTER TABLE submissions ADD COLUMN authorization_id TEXT COLLATE "C" NOT NULL DEFAULT '';
ALTER TABLE submissions ADD COLUMN authorization_revision BIGINT NOT NULL DEFAULT 0;
ALTER TABLE submissions ADD COLUMN authorized_kind TEXT COLLATE "C" NOT NULL DEFAULT '';
ALTER TABLE submissions ADD COLUMN authorized_id TEXT COLLATE "C" NOT NULL DEFAULT '';
ALTER TABLE submissions ADD COLUMN authorized_issuer TEXT COLLATE "C" NOT NULL DEFAULT '';

-- called is whether the provider was ever asked to take it. Of what waits for a
-- throttled provider that isn't known, so it counts as called.
ALTER TABLE submissions ADD COLUMN called BOOLEAN NOT NULL DEFAULT FALSE;
UPDATE submissions SET called = TRUE WHERE state NOT IN ('QUEUED', 'REVOKED_BEFORE_DISPATCH')
    OR state = 'QUEUED' AND failure_reason IN ('PROVIDER_THROTTLED', 'QUOTA_EXHAUSTED');
