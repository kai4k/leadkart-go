-- A member is told when their sales target is set (orders.target_plan_set.v1): a new category
-- of the closed catalogue (ADR 0008: a subscriber's category joins the catalogue with the event
-- it consumes). Additive: the CHECK is widened (dropped and re-added with one more value), no
-- row changes.

-- +goose Up
-- +goose StatementBegin

ALTER TABLE notifications.notifications DROP CONSTRAINT notifications_category_check;
ALTER TABLE notifications.notifications ADD CONSTRAINT notifications_category_check CHECK (category IN (
    'lead_assigned','lead_converted','order_confirmed',
    'order_delivered','work_item_assigned','work_item_overdue',
    'stock_expiring','stock_below_reorder','reminder','target_set'));

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DELETE FROM notifications.notifications WHERE category = 'target_set';
ALTER TABLE notifications.notifications DROP CONSTRAINT notifications_category_check;
ALTER TABLE notifications.notifications ADD CONSTRAINT notifications_category_check CHECK (category IN (
    'lead_assigned','lead_converted','order_confirmed',
    'order_delivered','work_item_assigned','work_item_overdue',
    'stock_expiring','stock_below_reorder','reminder'));

-- +goose StatementEnd
