-- Production lane Task 15 (staff two-step sign-in): the security notice a person gets when LeadKart staff
-- reset their second factor or one of their recovery codes is used. notification.Category and this CHECK
-- change together (ADR 0088, staff two-step sign-in).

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
        'email_change','members_added','member_signed_in_elsewhere',
        'account_security'));

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

-- Back to 20261213010001. NOT VALID: rows written under account_security stay (nothing is deleted); new
-- rows meet the older list.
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
        'email_change','members_added','member_signed_in_elsewhere')) NOT VALID;

-- +goose StatementEnd
