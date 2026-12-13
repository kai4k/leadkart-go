-- LeadKart Go — the Dispatch initiator of the dispatch saga (design X4E §2, §8, Task X4E-4).
--
-- The consignment note is the saga's initiator (design X4E, ADR 0086, which supersedes ADR 0072: the dispatch is no longer one transaction): a dispatch request saves it `dispatching`, Orders and Inventory
-- answer by event, and it ends `dispatched` or `dispatch_failed` with the refusing module's code. dispatch_failed
-- is not terminal (the note is one per order, so a failure the company can fix is tried again on it).
--
-- 1. The status CHECK gains `dispatching` and `dispatch_failed`.
-- 2. The note keeps its last attempt: dispatch_attempt_id (the UUIDv7 minted per accepted request, which guards
--    every answer), dispatch_requested_at (the stall clock; `stalled` is derived on read, never stored),
--    dispatch_requested_by (the actor of the outcome), dispatch_failure_code and dispatch_failed_at.
-- 3. idx_cn_tenant_lead_open is re-created with the two new statuses: a dispatching or dispatch_failed note is
--    still an open one for the Home's lead-scoped reads.
--
-- Pre-launch: no backfill. The Down refuses while a note is dispatching or dispatch_failed (roll forward instead).

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE dispatch.consignment_notes DROP CONSTRAINT consignment_notes_status_check;
ALTER TABLE dispatch.consignment_notes ADD CONSTRAINT consignment_notes_status_check CHECK (status IN (
    'pending','dispatching','dispatch_failed','dispatched','in_transit','delivered','failed'));

ALTER TABLE dispatch.consignment_notes
    ADD COLUMN dispatch_attempt_id    uuid        NULL,
    ADD COLUMN dispatch_requested_at  timestamptz NULL,
    ADD COLUMN dispatch_requested_by  uuid        NULL,
    ADD COLUMN dispatch_failure_code  varchar(200) NOT NULL DEFAULT '',
    ADD COLUMN dispatch_failed_at     timestamptz NULL,
    ADD CONSTRAINT chk_cn_dispatching_has_attempt CHECK (
        status <> 'dispatching'
        OR (dispatch_attempt_id IS NOT NULL AND dispatch_requested_at IS NOT NULL AND dispatch_requested_by IS NOT NULL)),
    ADD CONSTRAINT chk_cn_dispatch_failed_has_code CHECK (
        status <> 'dispatch_failed' OR (dispatch_failure_code <> '' AND dispatch_failed_at IS NOT NULL));

DROP INDEX dispatch.idx_cn_tenant_lead_open;
CREATE INDEX idx_cn_tenant_lead_open
    ON dispatch.consignment_notes (tenant_id, customer_lead_id)
    WHERE status IN ('pending', 'dispatching', 'dispatch_failed', 'dispatched', 'in_transit');

COMMENT ON COLUMN dispatch.consignment_notes.dispatch_attempt_id IS 'The last dispatch attempt (a UUIDv7 minted per accepted request): an answer for another attempt is ignored (design X4E §2).';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- is_platform lets the check see every company's rows under FORCE RLS.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM dispatch.consignment_notes WHERE status IN ('dispatching', 'dispatch_failed')) THEN
        RAISE EXCEPTION 'migration 20261212090004 down: a consignment note is dispatching or dispatch_failed (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;
SET LOCAL lock_timeout = '5s';

DROP INDEX dispatch.idx_cn_tenant_lead_open;
CREATE INDEX idx_cn_tenant_lead_open
    ON dispatch.consignment_notes (tenant_id, customer_lead_id)
    WHERE status IN ('pending', 'dispatched', 'in_transit');

ALTER TABLE dispatch.consignment_notes
    DROP CONSTRAINT chk_cn_dispatch_failed_has_code,
    DROP CONSTRAINT chk_cn_dispatching_has_attempt,
    DROP COLUMN dispatch_failed_at,
    DROP COLUMN dispatch_failure_code,
    DROP COLUMN dispatch_requested_by,
    DROP COLUMN dispatch_requested_at,
    DROP COLUMN dispatch_attempt_id;

ALTER TABLE dispatch.consignment_notes DROP CONSTRAINT consignment_notes_status_check;
ALTER TABLE dispatch.consignment_notes ADD CONSTRAINT consignment_notes_status_check CHECK (status IN (
    'pending','dispatched','in_transit','delivered','failed'));
-- +goose StatementEnd
