-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

-- The note list's docket search (GET /dispatch/consignment-notes?docket=) is a prefix range, never LIKE: behind
-- row-level security Postgres serves only comparisons from an index. The key is the docket lower-cased, compared
-- byte-wise, so the range [p, p||U+10FFFF) is the prefix.
ALTER TABLE dispatch.consignment_notes
    ADD COLUMN docket_number_key text COLLATE "C" GENERATED ALWAYS AS (lower(btrim(docket_number))) STORED;

CREATE INDEX idx_dispatch_consignment_notes_tenant_docket
    ON dispatch.consignment_notes (tenant_id, docket_number_key);

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

DROP INDEX dispatch.idx_dispatch_consignment_notes_tenant_docket;
ALTER TABLE dispatch.consignment_notes DROP COLUMN docket_number_key;

-- +goose StatementEnd
