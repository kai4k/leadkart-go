-- Admin-managed sign-in (ADR 0078): the inbox tells a member their sign-in email changed (an admin's
-- direct edit or their approved request) or that their email-change request was denied: one new
-- category, email_change. notification.Category and this CHECK change together; the list is the union
-- of 20261130070001 plus email_change. Widening a closed list: nothing a stored row holds becomes
-- invalid.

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
        'email_change'));

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

-- Back to the union of 20261130070001. NOT VALID: rows written under email_change stay (nothing is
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
        'purchase_order_overdue','purchase_bill_due')) NOT VALID;

-- +goose StatementEnd
