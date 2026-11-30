-- Leavers (ADR 0077), review fix wave: the reads that make a hand-over replay-safe and cheap.
--
-- A redelivered hand-over reuses the receiver of its batch's first history row and reports what the
-- whole batch moved (LVR-I5), so each module reads its assignment history by batch. CRM already has
-- idx_assignment_history_tenant_batch; Tasks gets its twin. The auto-assign loads read every candidate
-- at once (LVR-M5), and "when was this member last given one" is read from the assignment history in
-- both modules (one definition): Tasks has idx_work_item_assignment_history_assignee_assigned, CRM
-- gets its twin. Both new indexes are additive; nothing is backfilled (pre-launch).

-- +goose Up
-- +goose StatementBegin

CREATE INDEX idx_work_item_assignment_history_tenant_batch
    ON tasks.work_item_assignment_history (tenant_id, batch_id)
    INCLUDE (previous_assignee_membership_id, assignee_membership_id)
    WHERE batch_id IS NOT NULL;

CREATE INDEX idx_assignment_history_tenant_assignee_assigned
    ON crm.assignment_history (tenant_id, assignee_membership_id, assigned_at DESC);

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP INDEX IF EXISTS crm.idx_assignment_history_tenant_assignee_assigned;
DROP INDEX IF EXISTS tasks.idx_work_item_assignment_history_tenant_batch;

-- +goose StatementEnd
