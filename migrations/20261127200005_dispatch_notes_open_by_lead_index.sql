-- G5 final review FG-M2: the Home's lead-scoped dispatch reads walk the scope's OPEN notes only.
--
-- A rep's or a team lead's Home counts and lists the open notes (pending, dispatched, in transit) of the
-- scope's customer leads. idx_cn_tenant_lead_created holds every note a lead ever had, status is not in
-- it, so under a generic plan (which cannot see the lead array's size) those reads visited the scope's
-- whole history, delivered and failed notes included, with a heap fetch per note to test the status.
-- This partial index holds only the open notes, which are about one in a hundred, so the same reads are
-- bounded by the scope's open queue.
--
-- Additive; no row is rewritten.

-- +goose Up
SET LOCAL lock_timeout = '5s';

CREATE INDEX idx_cn_tenant_lead_open
    ON dispatch.consignment_notes (tenant_id, customer_lead_id)
    WHERE status IN ('pending', 'dispatched', 'in_transit');

-- +goose Down
SET LOCAL lock_timeout = '5s';

DROP INDEX IF EXISTS dispatch.idx_cn_tenant_lead_open;
