-- Lead follow-ups are CRM reminders (plan W3 lists 3, Task 8, decision D3; lead-linked work items are ADR 0076 W7): Tasks no longer makes callback or reorder
-- reminders, so the work-item type CHECK narrows to manual | follow_up | custom.
--
-- The migration never deletes or rewrites a row. Pre-launch no deployed environment holds the two types; a development
-- database that does fails this ADD CONSTRAINT loudly and is reset with the documented `task` reset command.

-- +goose Up
SET LOCAL lock_timeout = '5s';

ALTER TABLE tasks.work_items DROP CONSTRAINT work_items_type_check;
ALTER TABLE tasks.work_items ADD CONSTRAINT work_items_type_check CHECK (type IN ('manual','follow_up','custom'));

-- +goose Down
SET LOCAL lock_timeout = '5s';

ALTER TABLE tasks.work_items DROP CONSTRAINT work_items_type_check;
ALTER TABLE tasks.work_items ADD CONSTRAINT work_items_type_check
    CHECK (type IN ('manual','callback_reminder','reorder_reminder','follow_up','custom'));
