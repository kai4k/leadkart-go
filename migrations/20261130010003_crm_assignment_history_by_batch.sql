-- Leavers (ADR 0077): "the book X left" is selectable by its handover id.
--
-- A handover id is the batch id of every assignment-history row the handover wrote (leads, reminders,
-- tasks). The lead list filtered by that id, and the bulk call that hands the whole book on, read the
-- leads of one batch: an index on (tenant_id, batch_id) serves it instead of a scan of the append-only
-- table. Partial: single assignments leave batch_id NULL and are most of the table. lead_id rides
-- along so the batch's leads are read from the index alone. Additive; nothing is backfilled.

-- +goose Up
-- +goose StatementBegin

CREATE INDEX idx_assignment_history_tenant_batch
    ON crm.assignment_history (tenant_id, batch_id) INCLUDE (lead_id)
    WHERE batch_id IS NOT NULL;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP INDEX IF EXISTS crm.idx_assignment_history_tenant_batch;

-- +goose StatementEnd
