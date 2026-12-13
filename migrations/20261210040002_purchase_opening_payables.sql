-- Opening payables (workbook importer, Task 9; spec "Opening balances", ruling 16).
--
-- purchase.opening_payables holds what the company owed its suppliers on the day it moved to LeadKart,
-- from its old books: one row per open supplier bill (`bill`, with its number) and one `difference`
-- entry where a supplier's ledger total differs from its open bills. Like a purchase bill, the row IS
-- the payables projection: the imported values are written once, and only the settlement (paid,
-- outstanding) moves, under the row's lock, in the transaction of the payment (or the advance applied)
-- that is allocated to it. A negative open amount is an advance the company paid: it stands on account
-- in the supplier's balance and is never listed, aged or paid.
--
-- Never deleted (ADR 0071): SELECT, INSERT and UPDATE policies only, so under FORCE ROW LEVEL SECURITY
-- the application cannot delete a row, and 20261210040003_opening_balances_kept takes DELETE away from
-- the application role.
--
-- Pre-launch: a new table, nothing to backfill.

-- +goose Up
-- +goose StatementBegin

CREATE TABLE purchase.opening_payables (
    id                       uuid        PRIMARY KEY,
    tenant_id                uuid        NOT NULL,
    supplier_id              uuid        NOT NULL REFERENCES purchase.suppliers (id),
    kind                     text        NOT NULL CHECK (kind IN ('bill', 'difference')),
    number                   text        NOT NULL CHECK (length(number) <= 100),
    bill_date                date        NOT NULL,
    due_on                   date        NOT NULL,
    terms_days               integer     NOT NULL CHECK (terms_days BETWEEN 0 AND 365),
    -- the bill's full amount when the old books had it: information only
    bill_amount_paise        bigint      NULL,
    -- open at the cut-over: positive is owed, negative an advance paid
    open_paise               bigint      NOT NULL CHECK (open_paise <> 0),
    paid_paise               bigint      NOT NULL DEFAULT 0 CHECK (paid_paise >= 0),
    outstanding_paise        bigint      NOT NULL,
    import_id                uuid        NOT NULL,
    version                  bigint      NOT NULL DEFAULT 0,
    created_at               timestamptz NOT NULL,
    updated_at               timestamptz NOT NULL,
    -- the member who posted it, or the LeadKart operator's person when staff imported inside the
    -- company's operator scope without a membership there (ADR 0080); exactly one
    created_by_membership_id uuid        NULL,
    operator_person_id       uuid        NULL,

    CONSTRAINT purchase_opening_payables_author_check CHECK (num_nonnulls(created_by_membership_id, operator_person_id) = 1),
    CONSTRAINT purchase_opening_payables_bill_number_check CHECK (kind = 'difference' OR number <> ''),
    CONSTRAINT purchase_opening_payables_due_check CHECK (due_on >= bill_date),
    -- the settlement adds up; an advance is never paid, and nothing is paid below zero
    CONSTRAINT purchase_opening_payables_adds_up_check CHECK (outstanding_paise = open_paise - paid_paise),
    CONSTRAINT purchase_opening_payables_paid_check CHECK (paid_paise = 0 OR (open_paise > 0 AND outstanding_paise >= 0))
);

-- The payables list and ageing: the open ones by due date (the twin of idx_purchase_bills_payables).
CREATE INDEX idx_purchase_opening_payables_payables
    ON purchase.opening_payables (tenant_id, due_on, id)
    WHERE outstanding_paise > 0;
-- One supplier's openings: its statement (newest first) and its balance.
CREATE INDEX idx_purchase_opening_payables_supplier
    ON purchase.opening_payables (tenant_id, supplier_id, created_at DESC, id DESC);

ALTER TABLE purchase.opening_payables ENABLE ROW LEVEL SECURITY;
ALTER TABLE purchase.opening_payables FORCE  ROW LEVEL SECURITY;

CREATE POLICY opening_payables_select ON purchase.opening_payables
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY opening_payables_insert ON purchase.opening_payables
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY opening_payables_update ON purchase.opening_payables
    FOR UPDATE USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

COMMENT ON TABLE purchase.opening_payables IS
    'What the company owed a supplier at the cut-over to LeadKart, from the old books: one open bill or the ledger difference. Imported values written once; paid and outstanding move as payments are allocated. Negative = an advance paid. Never deleted.';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- Final review I2: the Down refuses while the table holds rows (pre-launch rollback of an empty
-- schema only). is_platform lets the check see every company's rows under FORCE RLS.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM purchase.opening_payables) THEN
        RAISE EXCEPTION 'migration 20261210040002 down: purchase.opening_payables holds rows; a rollback never destroys business records (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;

DROP TABLE IF EXISTS purchase.opening_payables;

-- +goose StatementEnd
