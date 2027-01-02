-- SPDX-License-Identifier: Apache-2.0
-- +goose Up
-- The files of an Uplink that keeps them in its database. It is empty with any
-- other storage.
CREATE TABLE blob_objects (
    object_key TEXT PRIMARY KEY,
    size_bytes BIGINT NOT NULL,
    sha256 TEXT NOT NULL, -- of data, in hex
    data BLOB NOT NULL
);
