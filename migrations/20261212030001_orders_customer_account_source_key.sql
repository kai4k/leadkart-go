-- A customer account carries its own import key (conformance design 2026-12-12 §4.2.1).
--
-- An account a workbook import lands records the import and the row's source key on the row itself:
-- the record and its claim are one insert, so they cannot diverge, and "known keys" (the spec's
-- already_there) is a read of this table. A unique partial index makes a key one account per company;
-- an account made by hand has none.
--
-- Pre-launch: nothing is backfilled. The Down migration fails, deliberately, while any account carries a
-- key: dropping the column would lose the claim of a landed row.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE orders.customer_accounts
    ADD COLUMN import_id  uuid NULL,
    ADD COLUMN source_key text NULL,
    ADD CONSTRAINT chk_orders_customer_accounts_source_key
        CHECK (source_key IS NULL OR char_length(source_key) BETWEEN 1 AND 200),
    ADD CONSTRAINT chk_orders_customer_accounts_origin
        CHECK ((import_id IS NULL) = (source_key IS NULL));

CREATE UNIQUE INDEX uq_orders_customer_accounts_source_key
    ON orders.customer_accounts (tenant_id, source_key)
    WHERE source_key IS NOT NULL;

COMMENT ON COLUMN orders.customer_accounts.source_key IS
    'The workbook row key the account landed from (an import); NULL for an account made by hand. One per company.';
COMMENT ON COLUMN orders.customer_accounts.import_id IS
    'The import that landed the account; NULL for an account made by hand.';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- is_platform lets the check see every company's rows under FORCE RLS.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM orders.customer_accounts WHERE source_key IS NOT NULL) THEN
        RAISE EXCEPTION 'migration 20261212030001 down: customer accounts carry import keys (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;
SET LOCAL lock_timeout = '5s';

DROP INDEX orders.uq_orders_customer_accounts_source_key;
ALTER TABLE orders.customer_accounts
    DROP CONSTRAINT chk_orders_customer_accounts_origin,
    DROP CONSTRAINT chk_orders_customer_accounts_source_key,
    DROP COLUMN source_key,
    DROP COLUMN import_id;
-- +goose StatementEnd
