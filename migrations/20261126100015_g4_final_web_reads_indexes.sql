-- G4 final review, the reads the web needs (BFF_API_CHANGES 4o):
--
--  * GET /tasks/work-items?open=true: the handover pages must never receive pages of finished tasks.
--    A partial index over the open states keeps the company-wide newest-first keyset walk on the open
--    rows only (the per-assignee walk already has idx_tasks_assignee_due).
--  * GET /crm/leads/{id}/reminders/closed: a lead's sent and cancelled reminders, newest closed first,
--    keyset on (closed instant, id). The closed instant is sent_at or cancelled_at, so the index is on
--    that expression and the read repeats it exactly.
--
-- Additive; no row is rewritten.

-- +goose Up
-- +goose StatementBegin

CREATE INDEX idx_tasks_tenant_open_due_id
    ON tasks.work_items (tenant_id, due_at DESC, id DESC)
    WHERE NOT is_deleted AND state IN ('pending', 'in_progress', 'overdue');

CREATE INDEX idx_crm_reminders_tenant_lead_closed
    ON crm.reminders (tenant_id, lead_id, (COALESCE(sent_at, cancelled_at)) DESC, id DESC)
    WHERE state <> 'pending';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP INDEX IF EXISTS crm.idx_crm_reminders_tenant_lead_closed;
DROP INDEX IF EXISTS tasks.idx_tasks_tenant_open_due_id;

-- +goose StatementEnd
