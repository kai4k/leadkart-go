-- An opening bill without a number is completed in the product: its number is filled once (lane OA round
-- 1; owner 2026-12-14; ADR 0081, the workbook importer: a row lands incomplete and its gap is filled later).
--
-- An opening receivable was posted once and never rewritten (20261210040003 took UPDATE away from the
-- application role, and orders.opening_receivables had no UPDATE policy). One change is now allowed on each
-- opening table: a bill whose number is empty gets one. Nothing else of an opening entry ever changes
-- through it: a number already set is imported history and stays as it is, a difference or an on-account
-- entry has no number to fill, and the fill cannot also rewrite another column.
--
--   * orders.opening_receivables: the application role gets UPDATE back, an UPDATE policy scoped like
--     the others, and a trigger that refuses every UPDATE but the fill (a row whose kind is 'bill', whose
--     number was '' and is not '' after, every other column unchanged).
--   * purchase.opening_payables: its settlement already moves (UPDATE of paid_paise, outstanding_paise, version,
--     updated_at). A trigger refuses a change of number but the fill, and a change of any imported column.
--
-- The trigger is the second line of defence: the domain (FillNumber) refuses the same changes first. Its
-- refusal is SQLSTATE 23514 (check_violation). A filled number takes the party's (number, date) key: the
-- bill indexes of 20261214010001 refuse a second bill with the same one (23505).
--
-- A migration of its own, listed in pg.PrivilegeRevokingMigrations after 20261210040003, so the repair
-- that re-runs the base grants and the revoking migrations (docs/deploy/production-checklist.md, "The
-- application role") re-runs this Up block after them: it gives UPDATE back on orders.opening_receivables.
-- pg.TablePrivilegeExceptions pins orders.opening_receivables to SELECT, INSERT and UPDATE.
--
-- IDEMPOTENT (the grant); the role part is a NO-OP where the role does not exist. Pre-launch: no backfill.

-- +goose Up
-- +goose StatementBegin

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        GRANT UPDATE ON orders.opening_receivables TO leadkart_app;
    END IF;
END
$$;

DROP POLICY IF EXISTS orders_opening_receivables_update ON orders.opening_receivables;
CREATE POLICY orders_opening_receivables_update ON orders.opening_receivables
    FOR UPDATE USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

CREATE OR REPLACE FUNCTION orders.guard_opening_receivable_update() RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    IF OLD.kind <> 'bill' OR OLD.number <> '' OR NEW.number = ''
       OR (to_jsonb(NEW) - 'number') IS DISTINCT FROM (to_jsonb(OLD) - 'number') THEN
        RAISE EXCEPTION 'an opening receivable is never rewritten: only a bill''s missing number is filled'
            USING ERRCODE = '23514', CONSTRAINT = 'orders_opening_receivables_fill_only';
    END IF;
    RETURN NEW;
END;
$$;

COMMENT ON FUNCTION orders.guard_opening_receivable_update() IS
    'Lane OA: an opening receivable is never rewritten; the one UPDATE allowed fills a bill''s empty number.';

DROP TRIGGER IF EXISTS trg_orders_opening_receivables_fill_only ON orders.opening_receivables;
CREATE TRIGGER trg_orders_opening_receivables_fill_only
    BEFORE UPDATE ON orders.opening_receivables
    FOR EACH ROW
    EXECUTE FUNCTION orders.guard_opening_receivable_update();

CREATE OR REPLACE FUNCTION purchase.guard_opening_payable_update() RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    IF NEW.number IS DISTINCT FROM OLD.number
       AND (OLD.kind <> 'bill' OR OLD.number <> '' OR NEW.number = '') THEN
        RAISE EXCEPTION 'an opening payable''s number is imported history: only a bill''s missing number is filled'
            USING ERRCODE = '23514', CONSTRAINT = 'opening_payables_number_fill_only';
    END IF;
    IF (to_jsonb(NEW) - ARRAY['number', 'paid_paise', 'outstanding_paise', 'version', 'updated_at'])
       IS DISTINCT FROM (to_jsonb(OLD) - ARRAY['number', 'paid_paise', 'outstanding_paise', 'version', 'updated_at']) THEN
        RAISE EXCEPTION 'an opening payable''s imported values are written once'
            USING ERRCODE = '23514', CONSTRAINT = 'opening_payables_imported_once';
    END IF;
    RETURN NEW;
END;
$$;

COMMENT ON FUNCTION purchase.guard_opening_payable_update() IS
    'Lane OA: an opening payable''s imported values are written once; its settlement moves and a bill''s empty number is filled once.';

DROP TRIGGER IF EXISTS trg_purchase_opening_payables_fill_only ON purchase.opening_payables;
CREATE TRIGGER trg_purchase_opening_payables_fill_only
    BEFORE UPDATE ON purchase.opening_payables
    FOR EACH ROW
    EXECUTE FUNCTION purchase.guard_opening_payable_update();

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP TRIGGER IF EXISTS trg_purchase_opening_payables_fill_only ON purchase.opening_payables;
DROP FUNCTION IF EXISTS purchase.guard_opening_payable_update();
DROP TRIGGER IF EXISTS trg_orders_opening_receivables_fill_only ON orders.opening_receivables;
DROP FUNCTION IF EXISTS orders.guard_opening_receivable_update();
DROP POLICY IF EXISTS orders_opening_receivables_update ON orders.opening_receivables;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        REVOKE UPDATE ON orders.opening_receivables FROM leadkart_app;
    END IF;
END
$$;

-- +goose StatementEnd
