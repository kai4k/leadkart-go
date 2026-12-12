-- Products and batches carry their own import provenance (conformance design 2026-12-12 §4.2.1): the
-- import that landed the record and the row's source key sit on the record itself, so the record and
-- its claim are one row and cannot diverge. A record made by hand has neither. Both columns are NULL
-- together (chk_*_origin_together); the key is 1 to 200 characters; a key is unique per company
-- (uq_*_source_key, partial: records made by hand have no key). The imports ledger no longer holds
-- these two kinds' claims (Lane V, V4).
--
-- Pre-launch: no existing row is touched (no backfill).
--
-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE inventory.products
    ADD COLUMN import_id  uuid NULL,
    ADD COLUMN source_key text NULL,
    ADD CONSTRAINT chk_products_source_key_length CHECK (source_key IS NULL OR char_length(source_key) BETWEEN 1 AND 200),
    ADD CONSTRAINT chk_products_origin_together CHECK ((import_id IS NULL) = (source_key IS NULL));
CREATE UNIQUE INDEX uq_products_source_key ON inventory.products (tenant_id, source_key) WHERE source_key IS NOT NULL;

ALTER TABLE inventory.batches
    ADD COLUMN import_id  uuid NULL,
    ADD COLUMN source_key text NULL,
    ADD CONSTRAINT chk_batches_source_key_length CHECK (source_key IS NULL OR char_length(source_key) BETWEEN 1 AND 200),
    ADD CONSTRAINT chk_batches_origin_together CHECK ((import_id IS NULL) = (source_key IS NULL));
CREATE UNIQUE INDEX uq_batches_source_key ON inventory.batches (tenant_id, source_key) WHERE source_key IS NOT NULL;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- Dropping the columns destroys the provenance of every imported record: the Down refuses while any
-- exists (a rollback never destroys business records; roll forward instead). is_platform lets the
-- check see every company's rows under FORCE RLS.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM inventory.products WHERE source_key IS NOT NULL)
        OR EXISTS (SELECT 1 FROM inventory.batches WHERE source_key IS NOT NULL) THEN
        RAISE EXCEPTION 'migration 20261212020001 down: imported products or batches carry a source key (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;
SET LOCAL lock_timeout = '5s';

DROP INDEX inventory.uq_batches_source_key;
ALTER TABLE inventory.batches
    DROP CONSTRAINT chk_batches_origin_together,
    DROP CONSTRAINT chk_batches_source_key_length,
    DROP COLUMN source_key,
    DROP COLUMN import_id;

DROP INDEX inventory.uq_products_source_key;
ALTER TABLE inventory.products
    DROP CONSTRAINT chk_products_origin_together,
    DROP CONSTRAINT chk_products_source_key_length,
    DROP COLUMN source_key,
    DROP COLUMN import_id;
-- +goose StatementEnd
