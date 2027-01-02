-- SPDX-License-Identifier: Apache-2.0
-- +goose Up
-- The files of an Uplink that keeps them in its database. It is empty with any
-- other storage.
CREATE TABLE blob_objects (
    object_key TEXT COLLATE "C" PRIMARY KEY,
    size_bytes BIGINT NOT NULL,
    sha256 TEXT COLLATE "C" NOT NULL, -- of data, in hex
    data BYTEA NOT NULL
);
