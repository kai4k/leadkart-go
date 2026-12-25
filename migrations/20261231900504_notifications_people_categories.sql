-- PBI-31: People and task review notices. notification.Category and this CHECK change together.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

-- The list is dropped only to be re-added with the new categories; no row is lost (ADR 0071).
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
        'account_security','marketplace_allowance','purchase_job_work_return_due','export',
        'leave_request','leave_decided','attendance_correction','attendance_correction_decided',
        'daily_report_due','daily_report_returned','performance_review_shared',
        'work_item_review','work_item_returned','work_item_due_soon'));

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

-- Back to 20261231700003. NOT VALID: rows written under the People categories stay (nothing is deleted).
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
        'account_security','marketplace_allowance','purchase_job_work_return_due','export')) NOT VALID;

-- +goose StatementEnd
