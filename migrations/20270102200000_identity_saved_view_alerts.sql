-- +goose Up
-- A saved marketplace view can ask to be told about new matching leads (PBI-72, MKT-15).
ALTER TABLE identity.saved_views ADD COLUMN alerts boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE identity.saved_views DROP COLUMN alerts;
