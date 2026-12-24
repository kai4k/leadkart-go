-- ADR 0094: the notice that an export is ready or failed. notification.Category and this CHECK change together.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

-- The list is dropped only to be re-added with the new category; no row is lost (ADR 0071).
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
        'account_security','marketplace_allowance','purchase_job_work_return_due','export'));

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

-- Back to 20261230140000. NOT VALID: rows written under export stay (nothing is deleted); new rows meet the older list.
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
        'account_security','marketplace_allowance','purchase_job_work_return_due')) NOT VALID;

-- +goose StatementEnd
