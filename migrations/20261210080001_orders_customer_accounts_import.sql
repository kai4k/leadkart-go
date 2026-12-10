-- Imported customer accounts (workbook importer, Task 8; spec "Customers").
--
-- A customer a workbook import brings lands as a CRM lead (source imported, stage converted) and, when
-- the file gives a credit limit or credit terms, an orders.customer_accounts row at version 1 with one
-- history row (reason "Imported"), both written in the import chunk's transaction.
--
-- Authorship (ADR 0080, preflight H1): an import LeadKart staff run inside the company's operator scope
-- has no membership there, so the account and its history row name the operator's person instead:
--   * customer_accounts.created_by_membership_id and updated_by_membership_id become NULL-able, with
--     operator_person_id; exactly one of created_by_membership_id and operator_person_id is set, and a
--     row is always attributed to someone (updated_by_membership_id, else the importing operator: a
--     member's later change sets updated_by_membership_id);
--   * customer_account_history.created_by_membership_id becomes NULL-able, with operator_person_id,
--     exactly one set.
--
-- Pre-launch: nothing is backfilled. The Down migration fails, deliberately, while an operator-imported
-- row exists: a rollback must not invent a membership.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE orders.customer_accounts
    ALTER COLUMN created_by_membership_id DROP NOT NULL,
    ALTER COLUMN updated_by_membership_id DROP NOT NULL,
    ADD COLUMN operator_person_id uuid NULL,
    ADD CONSTRAINT chk_orders_customer_accounts_one_author
        CHECK (num_nonnulls(created_by_membership_id, operator_person_id) = 1),
    ADD CONSTRAINT chk_orders_customer_accounts_updated_by
        CHECK (updated_by_membership_id IS NOT NULL OR operator_person_id IS NOT NULL);

ALTER TABLE orders.customer_account_history
    ALTER COLUMN created_by_membership_id DROP NOT NULL,
    ADD COLUMN operator_person_id uuid NULL,
    ADD CONSTRAINT chk_orders_customer_account_history_one_author
        CHECK (num_nonnulls(created_by_membership_id, operator_person_id) = 1);

COMMENT ON COLUMN orders.customer_accounts.operator_person_id IS
    'The LeadKart staff person who imported the account inside operator scope (ADR 0080); NULL otherwise.';
COMMENT ON COLUMN orders.customer_account_history.operator_person_id IS
    'The LeadKart staff person who made the change inside operator scope (an import, ADR 0080); NULL otherwise.';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE orders.customer_account_history
    DROP CONSTRAINT chk_orders_customer_account_history_one_author,
    DROP COLUMN operator_person_id,
    ALTER COLUMN created_by_membership_id SET NOT NULL;

ALTER TABLE orders.customer_accounts
    DROP CONSTRAINT chk_orders_customer_accounts_updated_by,
    DROP CONSTRAINT chk_orders_customer_accounts_one_author,
    DROP COLUMN operator_person_id,
    ALTER COLUMN updated_by_membership_id SET NOT NULL,
    ALTER COLUMN created_by_membership_id SET NOT NULL;
-- +goose StatementEnd
