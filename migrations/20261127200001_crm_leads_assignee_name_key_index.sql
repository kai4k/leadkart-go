-- G5 review RG2-I1: the customer-name search (LB-10) runs inside the caller's lead scope.
--
-- A sales executive or a team lead searches only the leads assigned to the members of their scope, so
-- the 2,000-match cap counts the leads they may see, never the whole company's (which both refused them
-- for matches they cannot see and told them how many there were). The scoped statement
-- (SearchLeadIDsByNameAssignedTo) binds the scope's members and the name-key range; this index serves
-- it as one range per member: company, member, then the lower-cased name key. Plain btree equality and
-- range comparisons, which are leakproof, so the index serves it behind row-level security (see
-- migration 20261126100033).
--
-- Additive; no row is rewritten.

-- +goose Up
SET LOCAL lock_timeout = '5s';

CREATE INDEX idx_crm_leads_tenant_assignee_name_key
    ON crm.crm_leads (tenant_id, assignee_membership_id, contact_name_key);

-- +goose Down
SET LOCAL lock_timeout = '5s';

DROP INDEX IF EXISTS crm.idx_crm_leads_tenant_assignee_name_key;
