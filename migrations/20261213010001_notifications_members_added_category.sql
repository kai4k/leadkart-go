-- X6a-4 (ADR 0083): the category that tells a manager of new reports covers a manual add as well as an
-- import chunk, so its wire name no longer says "imported". members_imported becomes members_added.
-- notification.Category and this CHECK change together. Pre-launch: no backfill; a dev database holding
-- members_imported rows is reset (the new CHECK is validated and would refuse them).
-- The topic identity.members_imported.v1 is import-only and is NOT renamed.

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
        'email_change','members_added','member_signed_in_elsewhere'));

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

-- Back to 20261208000001. NOT VALID: rows written under members_added stay (nothing is deleted); new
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
        'email_change','members_imported','member_signed_in_elsewhere')) NOT VALID;

-- +goose StatementEnd
