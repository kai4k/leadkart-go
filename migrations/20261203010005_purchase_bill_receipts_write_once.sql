-- purchase.bill_receipts is written once with its bill and never changed (select and insert policies
-- only), but the purchase schema's default privileges (20261130060002) handed the application role
-- UPDATE and DELETE on it too (review GOR-M17). This takes them away, so the write-once rule is the
-- role's as well as the policies' (pg.TablePrivilegeExceptions pins the table to SELECT and INSERT; the
-- boot check refuses a role that holds more). It is also the repair's step for the table: a repair
-- that re-runs the base grants (docs/deploy/production-checklist.md, "The application role") runs this
-- after them.
--
-- IDEMPOTENT; a NO-OP where the role does not exist.

-- +goose Up
-- +goose StatementBegin

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        REVOKE UPDATE, DELETE ON purchase.bill_receipts FROM leadkart_app;
    END IF;
END
$$;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        GRANT UPDATE, DELETE ON purchase.bill_receipts TO leadkart_app;
    END IF;
END
$$;

-- +goose StatementEnd
