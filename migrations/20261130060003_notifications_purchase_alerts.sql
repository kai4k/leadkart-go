-- LeadKart Go — two notification categories for the daily purchase alerts (PUR-I22): a purchase order
-- past its expected date, a supplier bill coming due or overdue. The category catalogue is closed: the
-- CHECK and notification.Category change together (the closed-catalogue rule of ADR 0036; the CHECK is
-- replaced, never loosened to free text).
--
-- +goose Up
-- +goose StatementBegin
ALTER TABLE notifications.notifications DROP CONSTRAINT notifications_category_check;
ALTER TABLE notifications.notifications ADD CONSTRAINT notifications_category_check CHECK (category IN (
    'lead_assigned','lead_converted','order_confirmed',
    'order_delivered','work_item_assigned','work_item_overdue',
    'stock_expiring','stock_below_reorder','reminder',
    'purchase_order_overdue','purchase_bill_due'));
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE notifications.notifications DROP CONSTRAINT notifications_category_check;
ALTER TABLE notifications.notifications ADD CONSTRAINT notifications_category_check CHECK (category IN (
    'lead_assigned','lead_converted','order_confirmed',
    'order_delivered','work_item_assigned','work_item_overdue',
    'stock_expiring','stock_below_reorder','reminder'));
-- +goose StatementEnd
