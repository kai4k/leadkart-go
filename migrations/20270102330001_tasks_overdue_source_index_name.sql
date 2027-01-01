-- The code knows the rule by this name; a rename cannot run beside a concurrent build.

-- +goose Up
ALTER INDEX tasks.uq_tasks_source_open_rebuilt RENAME TO uq_tasks_source_open;

-- +goose Down
ALTER INDEX tasks.uq_tasks_source_open RENAME TO uq_tasks_source_open_rebuilt;
