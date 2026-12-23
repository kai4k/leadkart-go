-- +goose Up
-- A tenant table no human authors says so on the table itself; TestArch_AuditChainColumnsOnTenantTables
-- reads the marker instead of a list in the test.
COMMENT ON TABLE identity.refresh_token_families IS 'no-author: session infrastructure (RFC 9700)';
COMMENT ON TABLE common.audit_log_entry IS 'no-author: audit log sink';
COMMENT ON TABLE identity.membership_permission_overrides IS 'no-author: permission family overlay state; its own audit columns';
COMMENT ON TABLE identity.permission_requests IS 'no-author: permission request workflow; carries approver_membership_id';
COMMENT ON TABLE inventory.alert_emissions IS 'no-author: system-emitted dedup ledger; subject_id+kind+day PK';
COMMENT ON TABLE orders.invoice_number_sequences IS 'no-author: gapless counter infra; (tenant, fy, kind) PK (ADR 0063 section 3)';
COMMENT ON TABLE orders.document_number_sequences IS 'no-author: gap-free QT-/SO- counter infra; (tenant, kind) PK';
COMMENT ON TABLE orders.policy_replica IS 'no-author: event-fed projection of the company policy (ADR 0070); the actor is in companysettings.policy_history';
COMMENT ON TABLE inventory.policy_replica IS 'no-author: event-fed projection of the company policy (ADR 0070); the actor is in companysettings.policy_history';
COMMENT ON TABLE purchase.policy_replica IS 'no-author: event-fed projection of the company policy (ADR 0070 D6); the actor is in companysettings.policy_history';
COMMENT ON TABLE tasks.lead_owner IS 'no-author: system watermark of applied lead-assigned events; the lead history names the actor';
COMMENT ON TABLE imports.import_chunks IS 'no-author: system-written dedup ledger; chunk_id PK (ADR 0080)';
COMMENT ON TABLE imports.claimed_keys IS 'no-author: event-fed read model of source keys, written only by the chunk-event subscriber (ADR 0084)';
COMMENT ON TABLE platform.lead_accounts IS 'no-author: per-company account created by the registration event; staff entitlement changes carry entitlement_set_by_person_id and the audit log';
COMMENT ON TABLE platform.lead_account_entries IS 'no-author: append-only ledger written by the purchase saga; the purchase is the author';
COMMENT ON TABLE crm.lead_purchase_links IS 'no-author: append-only link written by the purchase ingest; the lead it joins carries the actor';
COMMENT ON TABLE crm.distribution_picks IS 'no-author: append-only log of what the rules decided for a lead; the rules author is on crm.distribution_rules';
COMMENT ON TABLE inventory.product_stock_facts IS 'no-author: event-fed projection recomputed from inventory.batches; the batch and movement writes carry the actor';

-- +goose Down
COMMENT ON TABLE identity.refresh_token_families IS NULL;
COMMENT ON TABLE common.audit_log_entry IS NULL;
COMMENT ON TABLE identity.membership_permission_overrides IS NULL;
COMMENT ON TABLE identity.permission_requests IS NULL;
COMMENT ON TABLE inventory.alert_emissions IS NULL;
COMMENT ON TABLE orders.invoice_number_sequences IS NULL;
COMMENT ON TABLE orders.document_number_sequences IS NULL;
COMMENT ON TABLE orders.policy_replica IS NULL;
COMMENT ON TABLE inventory.policy_replica IS NULL;
COMMENT ON TABLE purchase.policy_replica IS NULL;
COMMENT ON TABLE tasks.lead_owner IS NULL;
COMMENT ON TABLE imports.import_chunks IS NULL;
COMMENT ON TABLE imports.claimed_keys IS NULL;
COMMENT ON TABLE platform.lead_accounts IS NULL;
COMMENT ON TABLE platform.lead_account_entries IS NULL;
COMMENT ON TABLE crm.lead_purchase_links IS NULL;
COMMENT ON TABLE crm.distribution_picks IS NULL;
COMMENT ON TABLE inventory.product_stock_facts IS NULL;
