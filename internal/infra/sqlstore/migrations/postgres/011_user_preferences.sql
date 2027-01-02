-- SPDX-License-Identifier: Apache-2.0
-- +goose Up
-- What each person set for their own view of Uplink.
CREATE TABLE user_preferences (
    principal TEXT COLLATE "C" PRIMARY KEY, -- as policy rules name it
    folded_priority_sections TEXT COLLATE "C" NOT NULL DEFAULT '[]',
    updated_at BIGINT NOT NULL
);
