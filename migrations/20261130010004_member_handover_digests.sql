-- Leavers (ADR 0077): the digests a finished handover sends.
--
-- Once the CRM and Tasks have both reported, identity emits one identity.member_handover_completed.v1 and
-- Notifications tells the admin what is left, the team lead what moved to someone else, each report who
-- their manager is now, and the new approver what now waits for them. The event is built from the
-- handover row, so the row keeps what the deactivation settled that the digests need: the team lead, who
-- moved, and how many permission requests were waiting on the leaver. Written once with the row.
-- The new inbox category is the digests' own. Additive; nothing is backfilled.

-- +goose Up
-- +goose StatementBegin

ALTER TABLE identity.member_handovers
    ADD COLUMN lead_membership_id uuid NULL,
    ADD COLUMN moved_report_ids   uuid[] NOT NULL DEFAULT '{}',
    ADD COLUMN requests_waiting   integer NOT NULL DEFAULT 0 CHECK (requests_waiting >= 0),
    ADD CONSTRAINT fk_member_handovers_lead
        FOREIGN KEY (lead_membership_id, tenant_id) REFERENCES identity.tenant_memberships (id, tenant_id);

ALTER TABLE notifications.notifications DROP CONSTRAINT notifications_category_check;
ALTER TABLE notifications.notifications ADD CONSTRAINT notifications_category_check CHECK (category IN (
    'lead_assigned','lead_converted','order_confirmed',
    'order_delivered','work_item_assigned','work_item_overdue',
    'stock_expiring','stock_below_reorder','reminder','member_handover'));

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DELETE FROM notifications.notifications WHERE category = 'member_handover';
ALTER TABLE notifications.notifications DROP CONSTRAINT notifications_category_check;
ALTER TABLE notifications.notifications ADD CONSTRAINT notifications_category_check CHECK (category IN (
    'lead_assigned','lead_converted','order_confirmed',
    'order_delivered','work_item_assigned','work_item_overdue',
    'stock_expiring','stock_below_reorder','reminder'));

ALTER TABLE identity.member_handovers
    DROP CONSTRAINT IF EXISTS fk_member_handovers_lead,
    DROP COLUMN IF EXISTS requests_waiting,
    DROP COLUMN IF EXISTS moved_report_ids,
    DROP COLUMN IF EXISTS lead_membership_id;

-- +goose StatementEnd
