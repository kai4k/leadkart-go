-- Apply credit, customers (plan 2 Task 8): an order sent back to quotation withdraws its consignment note in Dispatch's own
-- schema (ADR 0086). orders.order_reopened.v1 and the order's next orders.order_packed.v1 reach different Dispatch handlers
-- with no order between them (F7), so each decides by stored times, never by arrival:
--
-- 1. consignment_notes.packed_at: the pack of the order the note serves (the packed event's moment). A reopen withdraws
--    only a pending or dispatch_failed note of a pack before it; a pack newer than the note's refreshes it to pending.
--    Existing notes serve the pack they were created for: the Up fills packed_at from the row's own created_at (a
--    same-row derivation, pre-launch; nothing is read from another module).
-- 2. consignment_notes.status gains 'withdrawn' (never dispatched; the next pack refreshes it, a cancel fails it), and
--    withdrawn_at (the reopen that withdrew it), set exactly while the note is withdrawn.
-- 2b. consignment_notes.pending_repack_*: a newer pack of the order that reached Dispatch while the note was dispatching
--    (T8 re-review 2): its carrier, boxes, weight, delivery date, moment and author, recorded under the order's note lock
--    and applied when the attempt fails (a stored fact, never a retry); kept as a readable record when it succeeds. All
--    set or all NULL (the delivery date is optional within a set).
-- 3. dispatch.order_reopens: the latest reopen of each order, upserted to the greater time. A reopen that reaches Dispatch
--    before its pack's note exists is recorded here, so that older pack's late create lands withdrawn. A row is a fact
--    of the order, never deleted (no DELETE policy).
--
-- The note's writers of one order (the pack's create, the reopen's withdraw) serialise on the order's note lock, a
-- transaction-scoped advisory lock of (tenant, order) each takes first (consignmentnote.OrderNotesLocker): there may be no
-- row yet to lock. Lock order: the advisory lock, then the note row.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE dispatch.consignment_notes DROP CONSTRAINT consignment_notes_status_check;
ALTER TABLE dispatch.consignment_notes ADD CONSTRAINT consignment_notes_status_check CHECK (status IN (
    'pending','dispatching','dispatch_failed','dispatched','in_transit','delivered','failed','withdrawn'));

ALTER TABLE dispatch.consignment_notes
    ADD COLUMN packed_at    timestamptz NULL,
    ADD COLUMN withdrawn_at timestamptz NULL,
    ADD COLUMN pending_repack_packed_at             timestamptz NULL,
    ADD COLUMN pending_repack_carrier_name          text        NULL CHECK (length(pending_repack_carrier_name) BETWEEN 1 AND 200),
    ADD COLUMN pending_repack_box_count             integer     NULL CHECK (pending_repack_box_count > 0),
    ADD COLUMN pending_repack_weight_grams          bigint      NULL CHECK (pending_repack_weight_grams > 0),
    ADD COLUMN pending_repack_expected_delivery_at  timestamptz NULL,
    ADD COLUMN pending_repack_by_membership_id      uuid        NULL,
    ADD CONSTRAINT chk_cn_pending_repack_all_or_none CHECK (
        num_nulls(pending_repack_packed_at, pending_repack_carrier_name, pending_repack_box_count, pending_repack_weight_grams,
                  pending_repack_by_membership_id) IN (0, 5)
        AND (pending_repack_expected_delivery_at IS NULL OR pending_repack_packed_at IS NOT NULL));

-- pre-launch: an existing note serves the pack it was created for (its own row). is_platform lets the fill reach every
-- company's rows under FORCE RLS.
SELECT set_config('app.is_platform', 'true', true);
UPDATE dispatch.consignment_notes SET packed_at = created_at;
SELECT set_config('app.is_platform', '', true);

ALTER TABLE dispatch.consignment_notes
    ALTER COLUMN packed_at SET NOT NULL,
    ADD CONSTRAINT chk_cn_withdrawn_at_iff_withdrawn CHECK ((status = 'withdrawn') = (withdrawn_at IS NOT NULL));

COMMENT ON COLUMN dispatch.consignment_notes.packed_at IS 'The pack of the order this note serves: a reopen withdraws only a note of an earlier pack; a newer pack refreshes it (apply credit plan 2 T8).';
COMMENT ON COLUMN dispatch.consignment_notes.withdrawn_at IS 'The reopen (order sent back to quotation) that withdrew the note; set exactly while the note is withdrawn.';

CREATE TABLE dispatch.order_reopens (
    tenant_id   uuid        NOT NULL,
    order_id    uuid        NOT NULL,
    reopened_at timestamptz NOT NULL,
    -- the member who first reopened the order (orders.order_reopened.v1 by_membership_id); a later reopen moves
    -- reopened_at only
    created_by_membership_id uuid NOT NULL,
    PRIMARY KEY (tenant_id, order_id)
);

ALTER TABLE dispatch.order_reopens ENABLE ROW LEVEL SECURITY;
ALTER TABLE dispatch.order_reopens FORCE ROW LEVEL SECURITY;

-- a reopen is recorded and moved forward, never deleted: no DELETE policy
CREATE POLICY order_reopens_select ON dispatch.order_reopens
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY order_reopens_insert ON dispatch.order_reopens
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY order_reopens_update ON dispatch.order_reopens
    FOR UPDATE USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

COMMENT ON TABLE dispatch.order_reopens IS
    'The latest reopen (sent back to quotation) of each order, upserted to the greater time: a late create of an older pack''s note lands withdrawn (apply credit plan 2 T8). Tenant-scoped, FORCE RLS.';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- A withdrawn note, a recorded reopen or a pack recorded on a note is a business record (ADR 0071): the narrower CHECK would refuse the one and the
-- drop would lose the other. The Down refuses while either exists (roll forward instead). is_platform lets the check see
-- every company's rows under FORCE RLS.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM dispatch.consignment_notes WHERE status = 'withdrawn')
       OR EXISTS (SELECT 1 FROM dispatch.order_reopens)
       OR EXISTS (SELECT 1 FROM dispatch.consignment_notes WHERE pending_repack_packed_at IS NOT NULL) THEN
        RAISE EXCEPTION 'migration 20261215010010 down: a note is withdrawn or a reopen is recorded, or a pack waits on a note (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;
SET LOCAL lock_timeout = '5s';

DROP TABLE dispatch.order_reopens;

ALTER TABLE dispatch.consignment_notes
    DROP CONSTRAINT chk_cn_pending_repack_all_or_none,
    DROP COLUMN pending_repack_by_membership_id,
    DROP COLUMN pending_repack_expected_delivery_at,
    DROP COLUMN pending_repack_weight_grams,
    DROP COLUMN pending_repack_box_count,
    DROP COLUMN pending_repack_carrier_name,
    DROP COLUMN pending_repack_packed_at,
    DROP CONSTRAINT chk_cn_withdrawn_at_iff_withdrawn,
    DROP COLUMN withdrawn_at,
    DROP COLUMN packed_at;

ALTER TABLE dispatch.consignment_notes DROP CONSTRAINT consignment_notes_status_check;
ALTER TABLE dispatch.consignment_notes ADD CONSTRAINT consignment_notes_status_check CHECK (status IN (
    'pending','dispatching','dispatch_failed','dispatched','in_transit','delivered','failed'));
-- +goose StatementEnd
