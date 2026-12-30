-- SPDX-License-Identifier: Apache-2.0
-- +goose Up
-- search_text is what the owner of a delivery can see, in lower case.
-- message_id is for replies, and never shown.
ALTER TABLE message_contents ADD COLUMN size_bytes BIGINT NOT NULL DEFAULT 0;
ALTER TABLE message_contents ADD COLUMN search_text TEXT COLLATE "C" NOT NULL DEFAULT '';
ALTER TABLE message_contents ADD COLUMN message_id TEXT COLLATE "C" NOT NULL DEFAULT '';
ALTER TABLE deliveries ADD COLUMN search_text TEXT COLLATE "C" NOT NULL DEFAULT '';

-- The sender of a SUBMITTED draft, as it was submitted.
ALTER TABLE drafts ADD COLUMN frozen_address TEXT COLLATE "C" NOT NULL DEFAULT '';
ALTER TABLE drafts ADD COLUMN frozen_name TEXT COLLATE "C" NOT NULL DEFAULT '';
ALTER TABLE drafts ADD COLUMN frozen_reply_to TEXT COLLATE "C" NOT NULL DEFAULT '';

-- first_attempt_at is when the provider was first asked to take what is unanswered.
ALTER TABLE submissions ADD COLUMN first_attempt_at BIGINT NOT NULL DEFAULT 0;
ALTER TABLE submissions ADD COLUMN provider_message_id TEXT COLLATE "C" NOT NULL DEFAULT '';
CREATE INDEX submissions_provider_message ON submissions (connection_id, provider_message_id);

ALTER TABLE quarantine ADD COLUMN stored_bytes BIGINT NOT NULL DEFAULT 0;
CREATE INDEX attachments_object ON attachments (object_key);
CREATE INDEX events_occurred ON events (occurred_at);

-- Stored objects to delete from not_before on. One that is being written is here
-- too, until something refers to it, so that a crash leaves nothing behind.
-- size_bytes is NULL when it isn't known whether there is an object.
CREATE TABLE garbage (
    object_key TEXT COLLATE "C" PRIMARY KEY,
    object_version TEXT COLLATE "C" NOT NULL,
    size_bytes BIGINT,
    not_before BIGINT NOT NULL
);
CREATE INDEX garbage_due ON garbage (not_before);

-- The last event of each mailbox that was removed for its age.
CREATE TABLE event_floors (
    mailbox_id TEXT COLLATE "C" PRIMARY KEY,
    sequence BIGINT NOT NULL
);
