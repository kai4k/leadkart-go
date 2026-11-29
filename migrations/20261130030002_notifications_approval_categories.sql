-- Notifications: the two approval categories (backlog "approvals", design 2026-11-29 §4 "Events and
-- audit"; subscriber-decides fan-out per ADR 0063 §4).
--
--   approval_requested  a discount or write-off request waits for the recipient: the nearest member
--                       above the requester who may decide it (their limit covers it).
--   approval_decided    the recipient's own request was approved, rejected or superseded.
--
-- The closed category CHECK is dropped and re-added with the two new values: a widening, no row
-- changes. Pre-launch: nothing to backfill.

-- +goose Up
-- +goose StatementBegin

ALTER TABLE notifications.notifications DROP CONSTRAINT notifications_category_check;
ALTER TABLE notifications.notifications ADD CONSTRAINT notifications_category_check CHECK (category IN (
    'lead_assigned','lead_converted','order_confirmed',
    'order_delivered','work_item_assigned','work_item_overdue',
    'stock_expiring','stock_below_reorder','reminder',
    'approval_requested','approval_decided'));

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

ALTER TABLE notifications.notifications DROP CONSTRAINT notifications_category_check;
ALTER TABLE notifications.notifications ADD CONSTRAINT notifications_category_check CHECK (category IN (
    'lead_assigned','lead_converted','order_confirmed',
    'order_delivered','work_item_assigned','work_item_overdue',
    'stock_expiring','stock_below_reorder','reminder'));

-- +goose StatementEnd
