-- ADR 0076 section 6 (review G4 M-10): a member sees the work items assigned to their scope AND the
-- ones they assigned ("assigned by me"). The list predicate is
-- `assigned_to_membership_id = ANY(scope) OR assigned_by_membership_id = me`; without an index on the
-- assigner the OR arm cannot be an index scan and the whole company's tasks are filtered row by row.
--
-- Additive: an index only, no row touched. Checked with EXPLAIN on the shipped predicate
-- (TestWorkItemList_AssignedByArmUsesTheTenantAssignerIndex).

-- +goose Up
-- +goose StatementBegin
CREATE INDEX idx_tasks_work_items_tenant_assigned_by
    ON tasks.work_items (tenant_id, assigned_by_membership_id)
    WHERE NOT is_deleted;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP INDEX IF EXISTS tasks.idx_tasks_work_items_tenant_assigned_by;
-- +goose StatementEnd
