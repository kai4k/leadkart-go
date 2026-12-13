-- ADR 0079, owner decision 4 (2026-12-08): a company is told when a person it still has (Active or Inactive) signs in
-- to another company, so it can mark them Left: one new category, member_signed_in_elsewhere.
-- notification.Category and this CHECK change together; the list is the union of 20261207020004 plus
-- member_signed_in_elsewhere. Widening a closed list: nothing a stored row holds becomes invalid.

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
        'email_change','members_imported','member_signed_in_elsewhere'));

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

-- Back to the union of 20261207020004. NOT VALID: rows written under member_signed_in_elsewhere stay
-- (nothing is deleted); new rows meet the narrower list.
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
        'email_change','members_imported')) NOT VALID;

-- +goose StatementEnd
