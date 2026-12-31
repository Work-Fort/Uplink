-- SPDX-License-Identifier: Apache-2.0
-- +goose Up
-- The sanitized HTML of a draft, and of what was sent of it. '' for plain text only,
-- and for all mail that came in.
ALTER TABLE drafts ADD COLUMN body_html TEXT COLLATE "C" NOT NULL DEFAULT '';
ALTER TABLE message_contents ADD COLUMN body_html TEXT COLLATE "C" NOT NULL DEFAULT '';
