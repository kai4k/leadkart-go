-- PBI-50: the licence, payment, import and new-lead notices, and the member's muted categories.
-- notification.Category and this CHECK change together.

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
        'work_item_review','work_item_returned','work_item_due_soon',
        'licence_expiry','payment_received','import_done','new_lead'));

-- A row per category the member has switched off or on again; no row means on. The catalogue is the
-- domain's (notification.Category), which the command checks.
CREATE TABLE notifications.preferences (
    tenant_id     uuid        NOT NULL,
    membership_id uuid        NOT NULL,
    category      text        NOT NULL CHECK (length(category) BETWEEN 1 AND 100),
    muted         boolean     NOT NULL,
    updated_at    timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, membership_id, category)
);

COMMENT ON TABLE notifications.preferences IS 'no-author: membership_id is the member who chose; only they write their own row';

ALTER TABLE notifications.preferences ENABLE ROW LEVEL SECURITY;
ALTER TABLE notifications.preferences FORCE  ROW LEVEL SECURITY;

CREATE POLICY notification_preferences_select ON notifications.preferences
    FOR SELECT
    USING (tenant_id = app.current_tenant() OR app.is_platform());

CREATE POLICY notification_preferences_insert ON notifications.preferences
    FOR INSERT
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

CREATE POLICY notification_preferences_modify ON notifications.preferences
    FOR UPDATE
    USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP TABLE notifications.preferences;
-- Back to 20261231900504. NOT VALID: rows written under the new categories stay (nothing is deleted).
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
        'work_item_review','work_item_returned','work_item_due_soon')) NOT VALID;

-- +goose StatementEnd
