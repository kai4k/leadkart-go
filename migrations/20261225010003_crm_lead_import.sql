-- LeadKart Go — the leads workbook import (CRM lists part B, Task 9).
--
-- 1. crm.crm_leads keeps what an imported lead's row says about its next step until the lead's import
--    event is taken in: pending_note (the row's notes, at most 2000 characters) and pending_follow_up_at
--    (its next follow-up). The in-module subscriber of crm.leads_imported.v1 turns them into the lead's
--    note and one reminder, then clears both; a lead entered by hand never carries either.
-- 2. idx_crm_leads_tenant_imported_created serves the lead list's source=imported filter in the ordinary
--    statement (it no longer routes to the customers statement): the imported leads, newest first.
-- 3. The kind CHECK lists of the Import inbox take the two new kinds: leads (a lead per row) and
--    lead_follow_ups (a call per row, linked to its lead by key, so it may wait for one).
--
-- The kind lists are widened as migration 20261212060001 narrowed them (ADR 0084). Pre-launch: no backfill.
--
-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE crm.crm_leads
    ADD COLUMN pending_note         text        NULL,
    ADD COLUMN pending_follow_up_at timestamptz NULL,
    ADD CONSTRAINT chk_crm_leads_pending_note CHECK (pending_note IS NULL OR char_length(pending_note) BETWEEN 1 AND 2000),
    ADD CONSTRAINT chk_crm_leads_pending_only_imported CHECK ((pending_note IS NULL AND pending_follow_up_at IS NULL) OR import_id IS NOT NULL);

CREATE INDEX idx_crm_leads_tenant_imported_created
    ON crm.crm_leads (tenant_id, created_at DESC, id DESC)
    WHERE import_id IS NOT NULL;

ALTER TABLE imports.claimed_keys DROP CONSTRAINT claimed_keys_kind_check;
ALTER TABLE imports.claimed_keys ADD CONSTRAINT claimed_keys_kind_check
    CHECK (kind IN ('suppliers','products','batches','customers','leads','lead_follow_ups','customer_accounts',
                    'opening_receivables','opening_payables'));

ALTER TABLE imports.import_log DROP CONSTRAINT import_log_kind_check;
ALTER TABLE imports.import_log ADD CONSTRAINT import_log_kind_check
    CHECK (kind IN ('suppliers','products','batches','users','customers','leads','lead_follow_ups','customer_accounts',
                    'opening_receivables','opening_payables'));

ALTER TABLE imports.inbox_rows DROP CONSTRAINT inbox_rows_kind_check;
ALTER TABLE imports.inbox_rows ADD CONSTRAINT inbox_rows_kind_check
    CHECK (kind IN ('suppliers','products','batches','customers','leads','lead_follow_ups','customer_accounts',
                    'opening_receivables','opening_payables'));

ALTER TABLE imports.inbox_rows DROP CONSTRAINT inbox_rows_waiting_for_kind_check;
ALTER TABLE imports.inbox_rows ADD CONSTRAINT inbox_rows_waiting_for_kind_check
    CHECK (waiting_for_kind IN ('suppliers','products','batches','customers','leads','lead_follow_ups','customer_accounts',
                                'opening_receivables','opening_payables'));
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE imports.inbox_rows DROP CONSTRAINT inbox_rows_waiting_for_kind_check;
ALTER TABLE imports.inbox_rows ADD CONSTRAINT inbox_rows_waiting_for_kind_check
    CHECK (waiting_for_kind IN ('suppliers','products','batches','customers','customer_accounts',
                                'opening_receivables','opening_payables'));
ALTER TABLE imports.inbox_rows DROP CONSTRAINT inbox_rows_kind_check;
ALTER TABLE imports.inbox_rows ADD CONSTRAINT inbox_rows_kind_check
    CHECK (kind IN ('suppliers','products','batches','customers','customer_accounts',
                    'opening_receivables','opening_payables'));
ALTER TABLE imports.import_log DROP CONSTRAINT import_log_kind_check;
ALTER TABLE imports.import_log ADD CONSTRAINT import_log_kind_check
    CHECK (kind IN ('suppliers','products','batches','users','customers','customer_accounts',
                    'opening_receivables','opening_payables'));
ALTER TABLE imports.claimed_keys DROP CONSTRAINT claimed_keys_kind_check;
ALTER TABLE imports.claimed_keys ADD CONSTRAINT claimed_keys_kind_check
    CHECK (kind IN ('suppliers','products','batches','customers','customer_accounts',
                    'opening_receivables','opening_payables'));
DROP INDEX crm.idx_crm_leads_tenant_imported_created;
ALTER TABLE crm.crm_leads
    DROP CONSTRAINT chk_crm_leads_pending_only_imported,
    DROP CONSTRAINT chk_crm_leads_pending_note,
    DROP COLUMN pending_follow_up_at,
    DROP COLUMN pending_note;
-- +goose StatementEnd
