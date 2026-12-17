-- Apply credit, customers (plan 2 Task 8 fix round, review minors 3 and 5): Dispatch's records of an order's reopen and
-- cancel are kept.
--
-- 1. dispatch.order_reopens (migration 20261217010010) is recorded and moved forward, never deleted: the application
--    role keeps SELECT, INSERT and UPDATE (the upsert to the later reopen); the REVOKE below takes the schema's default
--    DELETE away, and pg.TablePrivilegeExceptions pins it.
-- 2. dispatch.order_cancellations: an order cancelled before its note exists, at a state with no note to wait for. A
--    packed order sent back to quotation and then cancelled may have its first pack's note still on its way: the
--    reopen, the cancel and the pack's create reach different Dispatch handlers in any order (F7). The cancel that finds
--    no note is recorded here, under the order's note lock, and the late create finds it and makes the note failed, as
--    the cancel would have (the cancel wins over the reopen). A cancel is recorded once and never changed or deleted:
--    SELECT and INSERT only (the insert keeps a cancel already recorded), the REVOKE takes the default UPDATE and DELETE.
--    One row per order cancelled before it had a note, orders never packed included: such a cancel is always recorded,
--    because it cannot know whether a pack of a reopened order is still on its way (cancel, then reopen, then the pack's
--    create, in that arrival order). The rows are bounded by the cancelled orders; a known choice (re-review N2).
--
-- IDEMPOTENT Up: the production checklist's grants repair re-runs it (it carries REVOKEs). Pre-launch: no backfill.

-- +goose Up
-- +goose StatementBegin

CREATE TABLE IF NOT EXISTS dispatch.order_cancellations (
    tenant_id    uuid        NOT NULL,
    order_id     uuid        NOT NULL,
    -- orders.order_cancelled.v1 reason and moment
    reason       text        NOT NULL CHECK (length(reason) <= 1000),
    cancelled_at timestamptz NOT NULL,
    -- the member who cancelled the order (orders.order_cancelled.v1 cancelled_by_membership_id)
    created_by_membership_id uuid NOT NULL,
    PRIMARY KEY (tenant_id, order_id)
);

ALTER TABLE dispatch.order_cancellations ENABLE ROW LEVEL SECURITY;
ALTER TABLE dispatch.order_cancellations FORCE  ROW LEVEL SECURITY;

-- recorded once, never changed or deleted: no UPDATE or DELETE policy
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_policies WHERE schemaname = 'dispatch' AND tablename = 'order_cancellations'
                   AND policyname = 'order_cancellations_select') THEN
        CREATE POLICY order_cancellations_select ON dispatch.order_cancellations
            FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_policies WHERE schemaname = 'dispatch' AND tablename = 'order_cancellations'
                   AND policyname = 'order_cancellations_insert') THEN
        CREATE POLICY order_cancellations_insert ON dispatch.order_cancellations
            FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
    END IF;
END
$$;

COMMENT ON TABLE dispatch.order_cancellations IS
    'An order cancelled before its consignment note existed (apply credit plan 2 T8): a late create of that order''s note lands failed. Recorded once under the order''s note lock; never changed or deleted. Tenant-scoped, FORCE RLS.';

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        GRANT SELECT, INSERT ON dispatch.order_cancellations TO leadkart_app;
        REVOKE UPDATE, DELETE ON dispatch.order_cancellations FROM leadkart_app;
        REVOKE DELETE ON dispatch.order_reopens FROM leadkart_app;
    END IF;
END
$$;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- A rollback never destroys business records (ADR 0071): it refuses while a cancel is recorded. is_platform lets the
-- check see every company's rows under FORCE RLS.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM dispatch.order_cancellations) THEN
        RAISE EXCEPTION 'migration 20261217010011 down: an order cancel is recorded (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;

DROP TABLE dispatch.order_cancellations;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        GRANT DELETE ON dispatch.order_reopens TO leadkart_app;
    END IF;
END
$$;
-- +goose StatementEnd
