-- A late task is still open: it keeps its source, so a replayed event cannot add a second one.
-- The new index is built before the old one goes so the rule never lapses.

-- +goose NO TRANSACTION
-- +goose Up
DROP INDEX CONCURRENTLY IF EXISTS tasks.uq_tasks_source_open_rebuilt;
CREATE UNIQUE INDEX CONCURRENTLY uq_tasks_source_open_rebuilt
    ON tasks.work_items (tenant_id, source_entity_type, source_entity_id)
    WHERE NOT is_deleted
      AND source_entity_type IS NOT NULL
      AND source_entity_id   IS NOT NULL
      AND state IN ('pending', 'in_progress', 'in_review', 'overdue');
DROP INDEX CONCURRENTLY IF EXISTS tasks.uq_tasks_source_open;

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS tasks.uq_tasks_source_open;
CREATE UNIQUE INDEX CONCURRENTLY uq_tasks_source_open
    ON tasks.work_items (tenant_id, source_entity_type, source_entity_id)
    WHERE NOT is_deleted
      AND source_entity_type IS NOT NULL
      AND source_entity_id   IS NOT NULL
      AND state IN ('pending', 'in_progress', 'in_review');
DROP INDEX CONCURRENTLY IF EXISTS tasks.uq_tasks_source_open_rebuilt;
