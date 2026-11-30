-- The backlog integration (int/backlog, 2026-11-30): two closed lists were each re-created by more than
-- one branch, every branch with only its own addition, so the migration that runs last decided which
-- values the database takes. This one re-creates both with the union, so every value of the domain's
-- closed catalogues is stored:
--
--   * notifications_category_check (the inbox categories, ADR 0063's inbox rule): leavers
--     (member_handover, 20261130010004), targets (target_set, 20261130020003), approvals
--     (approval_requested, approval_decided, 20261130030002), receivables (invoice_due_soon,
--     invoice_overdue, cheque_bounced, 20261130040005) and purchase (purchase_order_overdue,
--     purchase_bill_due, 20261130060003). notification.Category and this CHECK change together.
--   * document_number_sequences_kind_check (the Orders document numbers, ADR 0063): approvals
--     (write_off, 20261130030001) and receivables (deposit_slip, 20261130040004).
--
-- Each DROP CONSTRAINT only WIDENS a closed list: nothing a stored row holds becomes invalid. No other
-- branch's migration is edited. Nothing is live, so no backfill.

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
        'purchase_order_overdue','purchase_bill_due'));

ALTER TABLE orders.document_number_sequences DROP CONSTRAINT document_number_sequences_kind_check;
ALTER TABLE orders.document_number_sequences
    ADD CONSTRAINT document_number_sequences_kind_check CHECK (kind IN ('quotation', 'sales_order', 'write_off', 'deposit_slip'));

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

-- Back to the lists the previous migrations left (purchase's categories; receivables' kinds). NOT VALID:
-- rows written under the union stay as they are (nothing is deleted); new rows meet the narrower list.
ALTER TABLE orders.document_number_sequences DROP CONSTRAINT document_number_sequences_kind_check;
ALTER TABLE orders.document_number_sequences
    ADD CONSTRAINT document_number_sequences_kind_check CHECK (kind IN ('quotation', 'sales_order', 'deposit_slip')) NOT VALID;

ALTER TABLE notifications.notifications DROP CONSTRAINT notifications_category_check;
ALTER TABLE notifications.notifications
    ADD CONSTRAINT notifications_category_check CHECK (category IN (
        'lead_assigned','lead_converted','order_confirmed',
        'order_delivered','work_item_assigned','work_item_overdue',
        'stock_expiring','stock_below_reorder','reminder',
        'purchase_order_overdue','purchase_bill_due')) NOT VALID;

-- +goose StatementEnd
