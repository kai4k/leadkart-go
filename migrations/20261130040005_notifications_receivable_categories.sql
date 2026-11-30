-- Notification categories for the receivables feature (backlog receivables, designs
-- cheque-deposits-design.md and invoice-due-dates-design.md): an invoice due soon, an invoice
-- overdue, and a bounced cheque. The closed catalogue of notification categories is ADR 0063's
-- inbox rule; the DROP CONSTRAINT only WIDENS the list by three, nothing a stored row holds becomes
-- invalid. Nothing is live, so no backfill.

-- +goose Up
-- +goose StatementBegin

ALTER TABLE notifications.notifications DROP CONSTRAINT notifications_category_check;
ALTER TABLE notifications.notifications
    ADD CONSTRAINT notifications_category_check CHECK (category IN (
        'lead_assigned','lead_converted','order_confirmed',
        'order_delivered','work_item_assigned','work_item_overdue',
        'stock_expiring','stock_below_reorder','reminder',
        'invoice_due_soon','invoice_overdue','cheque_bounced'));

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

ALTER TABLE notifications.notifications DROP CONSTRAINT notifications_category_check;
ALTER TABLE notifications.notifications
    ADD CONSTRAINT notifications_category_check CHECK (category IN (
        'lead_assigned','lead_converted','order_confirmed',
        'order_delivered','work_item_assigned','work_item_overdue',
        'stock_expiring','stock_below_reorder','reminder'));

-- +goose StatementEnd
