-- SPDX-License-Identifier: Apache-2.0
-- +goose Up
-- The claimed sender, recipients and subject, so that a list needn't open each stored
-- message. '' when they aren't known here, as of items from before this.
ALTER TABLE quarantine ADD COLUMN summary TEXT NOT NULL DEFAULT '';
