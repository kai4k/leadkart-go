-- uq_notifications_once_per_source_event replaces it.

-- +goose NO TRANSACTION

-- +goose Up
DROP INDEX CONCURRENTLY IF EXISTS notifications.uq_notifications_once_per_source;

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS notifications.uq_notifications_once_per_source;
CREATE UNIQUE INDEX CONCURRENTLY uq_notifications_once_per_source
    ON notifications.notifications (tenant_id, recipient_membership_id, category, source_module, source_entity_type, source_entity_id)
    WHERE source_entity_id <> ''
      AND source_entity_type NOT IN ('work_item', 'cheque_bounced')
      AND NOT (source_entity_type = 'lead' AND category = 'lead_assigned');
