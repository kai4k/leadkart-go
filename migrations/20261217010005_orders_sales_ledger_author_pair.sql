-- Apply credit, customers (plan 2 Task 3 fix round, review C1): a sales-ledger line stores who issued the invoice or
-- credit note it came from as the document's author pair, the member or the LeadKart operator's person inside the
-- company's operator scope (ADR 0080), exactly one of them. Migration 20261217010004 gave orders.invoices that pair;
-- the ledger copied only issued_by_membership_id into a NOT NULL column, so an operator's invoice (membership NULL)
-- failed its issue with 23502.
--
--   * created_by_operator_person_id: the operator's person (an identity person id, not a foreign key: ADR 0001), or NULL;
--   * created_by_membership_id drops NOT NULL: an operator's line stores the person and no membership;
--   * orders_sales_ledger_author_check: exactly one of the two is set.
--
-- Pre-launch: every stored line has a membership and no person, so the CHECK holds for every row; nothing is
-- backfilled. No reader selects the author columns (the ledger is read by seller, product, customer and time).

-- +goose Up
-- +goose StatementBegin

SET LOCAL lock_timeout = '5s';

ALTER TABLE orders.sales_ledger
    ADD COLUMN created_by_operator_person_id uuid NULL,
    ALTER COLUMN created_by_membership_id DROP NOT NULL,
    ADD CONSTRAINT orders_sales_ledger_author_check
        CHECK (num_nonnulls(created_by_membership_id, created_by_operator_person_id) = 1);

COMMENT ON COLUMN orders.sales_ledger.created_by_operator_person_id IS
    'The LeadKart operator''s person who issued the source document inside the company''s operator scope (ADR 0080), or NULL for a member''s document; exactly one of it and created_by_membership_id is set.';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

-- is_platform lets the check see every company's rows under FORCE RLS. A line an operator authored has no membership
-- to fall back to, and the ledger is never rewritten (ADR 0071): such a database is recreated.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM orders.sales_ledger WHERE created_by_operator_person_id IS NOT NULL) THEN
        RAISE EXCEPTION 'migration 20261217010005 down: sales-ledger lines authored by an operator exist; a pre-launch database is recreated, never rewritten';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;

SET LOCAL lock_timeout = '5s';

ALTER TABLE orders.sales_ledger
    DROP CONSTRAINT orders_sales_ledger_author_check,
    ALTER COLUMN created_by_membership_id SET NOT NULL,
    DROP COLUMN created_by_operator_person_id;

-- +goose StatementEnd
