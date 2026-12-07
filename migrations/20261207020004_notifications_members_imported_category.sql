-- Bulk import (ADR 0080): an existing manager is told, once per chunk, how many people were imported to report to
-- them: one new category, members_imported. notification.Category and this CHECK change together; the
-- list is the union of 20261203020003 plus members_imported. Widening a
-- closed list: nothing a stored row holds becomes invalid.

-- +goose Up
-- +goose StatementBegin

ALTER TABLE notifications.notifications DROP CONSTRAINT notifications_category_check;
ALTER TABLE notifications.notifications
    ADD CONSTRAINT notifications_category_check CHECK (category IN (
        'lead_assigned','lead_converted','order_confirmed',
        'order_delivered','work_item_assigned','work_item_overdue',
        'stock_expiring','stock_below_reorder','reminder',
        'member_handover','target_set',
        'approval_requested','approval_decided',
        'invoice_due_soon','invoice_overdue','cheque_bounced',
        'purchase_order_overdue','purchase_bill_due',
        'email_change','members_imported'));

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

-- Back to the union of 20261203020003. NOT VALID: rows written under members_imported stay (nothing is
-- deleted); new rows meet the narrower list.
ALTER TABLE notifications.notifications DROP CONSTRAINT notifications_category_check;
ALTER TABLE notifications.notifications
    ADD CONSTRAINT notifications_category_check CHECK (category IN (
        'lead_assigned','lead_converted','order_confirmed',
        'order_delivered','work_item_assigned','work_item_overdue',
        'stock_expiring','stock_below_reorder','reminder',
        'member_handover','target_set',
        'approval_requested','approval_decided',
        'invoice_due_soon','invoice_overdue','cheque_bounced',
        'purchase_order_overdue','purchase_bill_due',
        'email_change')) NOT VALID;

-- +goose StatementEnd
