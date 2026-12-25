-- LeadKart Go — ADR 0097: a built export file is kept on its request row until it expires, not in a
-- bucket, and a report is no longer printed to PDF by the server.

-- +goose Up
-- +goose StatementBegin
DELETE FROM exports.requests WHERE format = 'pdf';
ALTER TABLE exports.requests DROP CONSTRAINT exports_requests_format_check;
ALTER TABLE exports.requests ADD CONSTRAINT exports_requests_format_check CHECK (format IN ('csv','xlsx','json'));
ALTER TABLE exports.requests DROP COLUMN object_key;
ALTER TABLE exports.requests ADD COLUMN content BYTEA;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE exports.requests DROP COLUMN content;
ALTER TABLE exports.requests ADD COLUMN object_key TEXT NOT NULL DEFAULT '';
ALTER TABLE exports.requests DROP CONSTRAINT exports_requests_format_check;
ALTER TABLE exports.requests ADD CONSTRAINT exports_requests_format_check CHECK (format IN ('csv','xlsx','json','pdf'));
-- +goose StatementEnd
