-- A notice that may repeat (a lead assigned again, a work item, a bounced cheque) was kept from doubling by a
-- 5-minute window: a later redelivery wrote it twice, and a second real one inside the window was lost. Such a
-- notice is now keyed by the event that caused it; every other source keeps '' and stays once per source.

-- +goose Up
SET LOCAL lock_timeout = '5s';

ALTER TABLE notifications.notifications ADD COLUMN source_event_id text NOT NULL DEFAULT '';

-- The repeating notices already stored have no event id; each is its own occurrence, so the new index accepts them.
SELECT set_config('app.is_platform', 'true', true);
UPDATE notifications.notifications SET source_event_id = id::text
WHERE  source_entity_type IN ('work_item', 'cheque_bounced')
   OR  (source_entity_type = 'lead' AND category = 'lead_assigned');
SELECT set_config('app.is_platform', '', true);

-- +goose Down
SET LOCAL lock_timeout = '5s';

ALTER TABLE notifications.notifications DROP COLUMN source_event_id;
