-- The stalled-saga gauge (leadkart.saga.stalled, internal/common/messaging) asks each saga-owning module, as the
-- platform, how many of its records are still pending past the stall bound (SagaStallAfter, 5 minutes since the
-- last request). Each count reads one partial index holding only the pending records, so it reads the few in
-- flight, never the history (TestSagaStallPG_PlanReadsOnlyThePendingIndex in each module).
--
-- tenant_id is INCLUDEd: the platform read still runs under FORCE RLS, whose policy qual
-- (tenant_id = app.current_tenant() OR app.is_platform()) names tenant_id, so without it the count would visit
-- the table for every pending row; with it the count is an Index Only Scan.
--
-- Pre-launch: plain CREATE INDEX, nothing to backfill.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

CREATE INDEX idx_purchase_grn_pending_requested ON purchase.goods_receipts (requested_at) INCLUDE (tenant_id)
    WHERE status = 'pending';
CREATE INDEX idx_purchase_dn_pending_requested ON purchase.debit_notes (requested_at) INCLUDE (tenant_id)
    WHERE status = 'pending';
CREATE INDEX idx_cn_dispatching_requested ON dispatch.consignment_notes (dispatch_requested_at) INCLUDE (tenant_id)
    WHERE status = 'dispatching';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

DROP INDEX dispatch.idx_cn_dispatching_requested;
DROP INDEX purchase.idx_purchase_dn_pending_requested;
DROP INDEX purchase.idx_purchase_grn_pending_requested;
-- +goose StatementEnd
