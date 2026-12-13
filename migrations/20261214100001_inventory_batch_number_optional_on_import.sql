-- A batch row of a workbook import may come without a batch number: MARG's "no batch" row holds real
-- stock (owner, 2026-12-14: "leave notes to fix for the things we can not find in MARG"; ADR 0081,
-- amendment "a row that only lacks data lands"). Such a batch lands incomplete, its batch_number NULL
-- and named in missing_fields; its stock counts, but nothing of it is reserved, sold, invoiced or
-- shipped until a person sets the number (batch.ErrBatchNumberMissing): the number is printed on every
-- pharma invoice. A batch made by hand or by a goods receipt still has one (the domain requires it), and
-- the length CHECK still holds a number that is present.
--
-- uq_batches_product_number stays as it is: a unique index treats NULLs as distinct (NULLS DISTINCT, the
-- default), so it holds a number that is present and lets two numberless batches of one product both land,
-- each keyed by its import source key (uq_batches_source_key). Making it partial would change the plans that
-- join a batch by its product (the ledger and stock-page gates read it). The empty string is never stored:
-- the repository writes NULL, and the length CHECK refuses ''.
--
-- Pre-launch: no existing row is touched (no backfill). The Down refuses while any batch has no number:
-- a rollback must not invent one (roll forward instead).

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE inventory.batches
    ALTER COLUMN batch_number DROP NOT NULL;

COMMENT ON COLUMN inventory.batches.batch_number IS
    'The manufacturer''s batch number, unique per product. NULL only on an imported batch that had none: it takes stock in but is never reserved or sold until the number is set.';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- is_platform lets the check see every company's rows under FORCE RLS.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM inventory.batches WHERE batch_number IS NULL) THEN
        RAISE EXCEPTION 'migration 20261214100001 down: a batch has no batch number (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;
SET LOCAL lock_timeout = '5s';

COMMENT ON COLUMN inventory.batches.batch_number IS NULL;

ALTER TABLE inventory.batches
    ALTER COLUMN batch_number SET NOT NULL;
-- +goose StatementEnd
