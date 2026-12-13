-- An imported customer's owner (owner decision 2026-12-14, lane OW). A workbook's Customers sheet may name
-- the team member who owns a customer by the member's mobile (Owner mobile) and/or sign-in email (Owner
-- email). When a current member holds the email or the mobile, the import assigns the customer to them.
-- When nobody does yet, the customer lands unowned and keeps the keys its import named: that is the wait.
-- The owner relink subscriber (CRM, on Identity's member events and on CRM's own customers_imported) finds
-- the customers waiting on a key when a member with that key arrives, assigns them and clears both keys.
-- Any assignment clears them too, so a hand assignment always wins.
--
-- Two nullable columns, one per kind of key (not one tagged column): each is matched by equality on its own
-- partial index, and each keeps its own CHECK. pending_owner_mobile is E.164 (+91, 6 to 9, nine digits);
-- pending_owner_email is the address as Identity stores it (lower case). A customer someone owns waits on
-- nobody (chk_crm_leads_pending_owner_unowned).
--
-- Pre-launch: no existing row is touched (no backfill). Read and written only by CRM.
--
-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE crm.crm_leads
    ADD COLUMN pending_owner_mobile text NULL,
    ADD COLUMN pending_owner_email text NULL,
    ADD CONSTRAINT chk_crm_leads_pending_owner_mobile CHECK (pending_owner_mobile IS NULL OR pending_owner_mobile ~ '^\+91[6-9][0-9]{9}$'),
    ADD CONSTRAINT chk_crm_leads_pending_owner_email CHECK (pending_owner_email IS NULL OR (char_length(pending_owner_email) BETWEEN 3 AND 254 AND pending_owner_email = lower(pending_owner_email))),
    ADD CONSTRAINT chk_crm_leads_pending_owner_unowned CHECK ((pending_owner_mobile IS NULL AND pending_owner_email IS NULL) OR assignee_membership_id IS NULL);
-- The relink reads a company's waiting customers by the keys a member holds; partial, as few customers wait.
CREATE INDEX idx_crm_leads_pending_owner_mobile ON crm.crm_leads (tenant_id, pending_owner_mobile) WHERE pending_owner_mobile IS NOT NULL;
CREATE INDEX idx_crm_leads_pending_owner_email ON crm.crm_leads (tenant_id, pending_owner_email) WHERE pending_owner_email IS NOT NULL;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- Dropping the columns forgets which member an imported customer waits for: the Down refuses while any
-- waits (a rollback never destroys business data; roll forward instead). is_platform lets the check see
-- every company's rows under FORCE RLS.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM crm.crm_leads WHERE pending_owner_mobile IS NOT NULL OR pending_owner_email IS NOT NULL) THEN
        RAISE EXCEPTION 'migration 20261214200002 down: a customer waits on its owner (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;
SET LOCAL lock_timeout = '5s';

DROP INDEX crm.idx_crm_leads_pending_owner_email;
DROP INDEX crm.idx_crm_leads_pending_owner_mobile;
ALTER TABLE crm.crm_leads
    DROP CONSTRAINT chk_crm_leads_pending_owner_unowned,
    DROP CONSTRAINT chk_crm_leads_pending_owner_email,
    DROP CONSTRAINT chk_crm_leads_pending_owner_mobile,
    DROP COLUMN pending_owner_email,
    DROP COLUMN pending_owner_mobile;
-- +goose StatementEnd
