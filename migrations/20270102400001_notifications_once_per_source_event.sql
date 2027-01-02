-- +goose NO TRANSACTION

-- +goose Up
DROP INDEX CONCURRENTLY IF EXISTS notifications.uq_notifications_once_per_source_event;
CREATE UNIQUE INDEX CONCURRENTLY uq_notifications_once_per_source_event
    ON notifications.notifications (tenant_id, recipient_membership_id, category, source_module, source_entity_type, source_entity_id, source_event_id)
    WHERE source_entity_id <> '';

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS notifications.uq_notifications_once_per_source_event;
