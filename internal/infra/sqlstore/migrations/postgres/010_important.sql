-- SPDX-License-Identifier: Apache-2.0
-- +goose Up
-- Whether a delivery is important in its mailbox. Mail from before this isn't.
ALTER TABLE deliveries ADD COLUMN is_important BOOLEAN NOT NULL DEFAULT FALSE;
CREATE INDEX deliveries_important ON deliveries (mailbox_id, folder, is_important, id);

-- What a person last said of mail from a sender, for what arrives after that.
CREATE TABLE sender_importance (
    mailbox_id TEXT COLLATE "C" NOT NULL REFERENCES mailboxes (id),
    address TEXT COLLATE "C" NOT NULL,
    is_important BOOLEAN NOT NULL,
    PRIMARY KEY (mailbox_id, address)
);

-- To find what a mailbox wrote before, when mail arrives.
CREATE INDEX deliveries_thread ON deliveries (mailbox_id, thread_key);
CREATE INDEX message_contents_message_id ON message_contents (message_id);
CREATE INDEX submission_recipients_address ON submission_recipients (address);
