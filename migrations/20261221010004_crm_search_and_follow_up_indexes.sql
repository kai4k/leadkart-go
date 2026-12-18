-- The indexes behind finding a lead by phone or GSTIN and behind the follow-ups worklist (plan W3 lists 3,
-- Task 4). phone_key, gstin_key (migration 20261221010002) are byte-ordered, so a prefix is a range.
--
--   idx_crm_leads_tenant_phone_key           the company's phone search (exact or prefix), and the leads
--                                            list's `phone` filter
--   idx_crm_leads_tenant_assignee_phone_key  the same inside one member's book, one walk per member
--   idx_crm_leads_tenant_gstin_key           the exact GSTIN search; duplicate detection on import and
--                                            the record search of the customers list reuse it
--   idx_crm_reminders_tenant_pending_due     the company's pending reminders by due time, id: the
--                                            follow-ups worklist in due order, either direction
--
-- Additive: no row is rewritten.

-- +goose Up
SET LOCAL lock_timeout = '5s';

CREATE INDEX idx_crm_leads_tenant_phone_key
    ON crm.crm_leads (tenant_id, phone_key, id);
CREATE INDEX idx_crm_leads_tenant_assignee_phone_key
    ON crm.crm_leads (tenant_id, assignee_membership_id, phone_key, id);
CREATE INDEX idx_crm_leads_tenant_gstin_key
    ON crm.crm_leads (tenant_id, gstin_key) WHERE gstin_key IS NOT NULL;
CREATE INDEX idx_crm_reminders_tenant_pending_due
    ON crm.reminders (tenant_id, due_at, id) WHERE state = 'pending';

-- +goose Down
SET LOCAL lock_timeout = '5s';

DROP INDEX crm.idx_crm_reminders_tenant_pending_due;
DROP INDEX crm.idx_crm_leads_tenant_gstin_key;
DROP INDEX crm.idx_crm_leads_tenant_assignee_phone_key;
DROP INDEX crm.idx_crm_leads_tenant_phone_key;
