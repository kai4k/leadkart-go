-- Test-only seeding and probes for the CRM integration tests (package seeddb). Run as the schema owner (or, where a
-- test says so, inside a tenant transaction). Not shipped: no production code calls these.

-- name: SeedReplicaRole :exec
SELECT set_config('session_replication_role', 'replica', false);

-- name: SeedCompanyLeads :exec
INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, assignee_membership_id, created_at)
SELECT left(encode(sha256(convert_to(sqlc.arg(prefix)::text ||'l' || g, 'UTF8')), 'hex'), 32)::uuid, left(encode(sha256(convert_to(sqlc.arg(prefix)::text ||'t' || (g % 6), 'UTF8')), 'hex'), 32)::uuid, 'new', 'warm', 'Store ' || g, '+9195' || lpad(g::text, 8, '0'),
       CASE WHEN g % 10 <> 0 THEN left(encode(sha256(convert_to(sqlc.arg(prefix)::text ||'a' || (g % 400), 'UTF8')), 'hex'), 32)::uuid END, now() - (g || ' minutes')::interval
FROM generate_series(0, 59999) g;

-- name: SeedRemindersScoped :exec
INSERT INTO crm.reminders (id, tenant_id, lead_id, assigned_to_membership_id, type, state, due_at, created_at)
SELECT gen_random_uuid(), left(encode(sha256(convert_to(sqlc.arg(prefix)::text ||'t' || (g % 6), 'UTF8')), 'hex'), 32)::uuid, left(encode(sha256(convert_to(sqlc.arg(prefix)::text ||'l' || (g % 3000), 'UTF8')), 'hex'), 32)::uuid, left(encode(sha256(convert_to(sqlc.arg(prefix)::text ||'a' || ((g / 6) % 20), 'UTF8')), 'hex'), 32)::uuid,
       'manual', 'pending', now() + (g || ' minutes')::interval, now()
FROM generate_series(1, 60000) g;

-- name: SeedRemindersPending :exec
INSERT INTO crm.reminders (id, tenant_id, lead_id, assigned_to_membership_id, type, state, due_at, created_at)
SELECT gen_random_uuid(), left(encode(sha256(convert_to(sqlc.arg(prefix)::text ||'t' || (g % 6), 'UTF8')), 'hex'), 32)::uuid, left(encode(sha256(convert_to(sqlc.arg(prefix)::text ||'l' || (g % 3000), 'UTF8')), 'hex'), 32)::uuid, left(encode(sha256(convert_to(sqlc.arg(prefix)::text ||'a' || (g % 400), 'UTF8')), 'hex'), 32)::uuid,
       'manual', 'pending', now() + (g || ' minutes')::interval, now()
FROM generate_series(1, 60000) g;

-- name: SeedRemindersSent :exec
INSERT INTO crm.reminders (id, tenant_id, lead_id, assigned_to_membership_id, type, state, due_at, created_at, sent_at, marked_sent_by_membership_id)
SELECT gen_random_uuid(), left(encode(sha256(convert_to(sqlc.arg(prefix)::text ||'t' || (g % 6), 'UTF8')), 'hex'), 32)::uuid, left(encode(sha256(convert_to(sqlc.arg(prefix)::text ||'l' || (g % 3000), 'UTF8')), 'hex'), 32)::uuid, left(encode(sha256(convert_to(sqlc.arg(prefix)::text ||'a' || (g % 400), 'UTF8')), 'hex'), 32)::uuid,
       'manual', 'sent', now() + (g || ' minutes')::interval, now(), now() - (g || ' minutes')::interval, left(encode(sha256(convert_to(sqlc.arg(prefix)::text ||'a' || (g % 400), 'UTF8')), 'hex'), 32)::uuid
FROM generate_series(1, 60000) g;

-- name: SeedRemindersDueScan :exec
INSERT INTO crm.reminders (id, tenant_id, lead_id, assigned_to_membership_id, type, state, due_at, created_at, due_notified_at)
SELECT gen_random_uuid(), left(encode(sha256(convert_to(sqlc.arg(prefix)::text ||'t' || (g % 6), 'UTF8')), 'hex'), 32)::uuid, left(encode(sha256(convert_to(sqlc.arg(prefix)::text ||'l' || (g % 3000), 'UTF8')), 'hex'), 32)::uuid, left(encode(sha256(convert_to(sqlc.arg(prefix)::text ||'a' || (g % 400), 'UTF8')), 'hex'), 32)::uuid,
       'manual', 'pending', now() + ((g - 30000) || ' minutes')::interval, now(), CASE WHEN g % 5 = 0 THEN now() END
FROM generate_series(1, 60000) g;

-- name: SeedRemindersWalks :exec
INSERT INTO crm.reminders (id, tenant_id, lead_id, assigned_to_membership_id, type, state, due_at, created_at, responsible_membership_id, lead_owner_membership_id)
SELECT gen_random_uuid(), left(encode(sha256(convert_to(sqlc.arg(prefix)::text ||'t' || (g % 6), 'UTF8')), 'hex'), 32)::uuid, left(encode(sha256(convert_to(sqlc.arg(prefix)::text ||'l' || (g % 3000), 'UTF8')), 'hex'), 32)::uuid, left(encode(sha256(convert_to(sqlc.arg(prefix)::text ||'a' || (g % 400), 'UTF8')), 'hex'), 32)::uuid,
       'manual', 'pending', now() + (g || ' minutes')::interval, now(),
       CASE WHEN g % 20 = 0 THEN left(encode(sha256(convert_to(sqlc.arg(prefix)::text ||'s' || (g % 40), 'UTF8')), 'hex'), 32)::uuid END,
       CASE WHEN (g % 3000) % 10 <> 0 THEN left(encode(sha256(convert_to(sqlc.arg(prefix)::text ||'a' || ((g % 3000) % 400), 'UTF8')), 'hex'), 32)::uuid END
FROM generate_series(1, 60000) g;

-- name: SeedRemindersManyLeads :exec
INSERT INTO crm.reminders (id, tenant_id, lead_id, assigned_to_membership_id, type, state, due_at, created_at, responsible_membership_id, lead_owner_membership_id)
SELECT gen_random_uuid(), left(encode(sha256(convert_to(sqlc.arg(prefix)::text ||'t' || (g % 6), 'UTF8')), 'hex'), 32)::uuid, left(encode(sha256(convert_to(sqlc.arg(prefix)::text ||'l' || (g % 3000), 'UTF8')), 'hex'), 32)::uuid, left(encode(sha256(convert_to(sqlc.arg(prefix)::text ||'a' || (g % 400), 'UTF8')), 'hex'), 32)::uuid,
       'manual', 'pending', now() + (g || ' minutes')::interval, now(), NULL, NULL
FROM generate_series(1, 60000) g;

-- name: SeedRemindersOfATeam :exec
INSERT INTO crm.reminders (id, tenant_id, lead_id, assigned_to_membership_id, type, state, due_at, created_at)
SELECT gen_random_uuid(), left(encode(sha256(convert_to(sqlc.arg(prefix)::text ||'t0', 'UTF8')), 'hex'), 32)::uuid, left(encode(sha256(convert_to(sqlc.arg(prefix)::text ||'l' || ((g % 500) * 6), 'UTF8')), 'hex'), 32)::uuid, left(encode(sha256(convert_to(sqlc.arg(prefix)::text ||'a' || (g % 400), 'UTF8')), 'hex'), 32)::uuid,
       'manual', 'pending',
       CASE WHEN (g % 500) IN (0, 10, 20) THEN now() + interval '1000 days' + (g || ' minutes')::interval ELSE now() + (g || ' minutes')::interval END,
       now()
FROM generate_series(1, 100000) g;

-- name: SeedTeamLeadOwners :exec
UPDATE crm.crm_leads l SET assignee_membership_id = left(encode(sha256(convert_to('bm' || (n.rn % 200), 'UTF8')), 'hex'), 32)::uuid
FROM (SELECT id, row_number() OVER (ORDER BY id) AS rn FROM crm.crm_leads
      WHERE tenant_id = left(encode(sha256(convert_to('bt0', 'UTF8')), 'hex'), 32)::uuid AND id NOT IN (left(encode(sha256(convert_to('bl0', 'UTF8')), 'hex'), 32)::uuid, left(encode(sha256(convert_to('bl60', 'UTF8')), 'hex'), 32)::uuid, left(encode(sha256(convert_to('bl120', 'UTF8')), 'hex'), 32)::uuid)) n
WHERE l.id = n.id;

-- name: SeedPoolLeadsOfATeam :exec
UPDATE crm.crm_leads SET assignee_membership_id = NULL WHERE id IN (left(encode(sha256(convert_to('bl0', 'UTF8')), 'hex'), 32)::uuid, left(encode(sha256(convert_to('bl60', 'UTF8')), 'hex'), 32)::uuid, left(encode(sha256(convert_to('bl120', 'UTF8')), 'hex'), 32)::uuid);

-- name: SeedReminderLeadOwners :exec
UPDATE crm.reminders r SET lead_owner_membership_id = l.assignee_membership_id
FROM crm.crm_leads l WHERE l.id = r.lead_id AND r.tenant_id = left(encode(sha256(convert_to('bt0', 'UTF8')), 'hex'), 32)::uuid;

-- name: VacuumAnalyzeReminders :exec
VACUUM (ANALYZE) crm.reminders;

-- name: LeadAssigneesOf :many
SELECT DISTINCT assignee_membership_id::text FROM crm.crm_leads WHERE tenant_id = sqlc.arg(tenant_id)::text::uuid AND assignee_membership_id IS NOT NULL ORDER BY 1;

-- name: PendingReminderLeadOwnersOf :many
SELECT DISTINCT lead_owner_membership_id::text FROM crm.reminders WHERE tenant_id = sqlc.arg(tenant_id)::text::uuid AND state = 'pending' AND lead_owner_membership_id IS NOT NULL;

-- name: FirstPendingReminderIDsOf :many
SELECT r.id::text FROM crm.reminders r JOIN crm.crm_leads l ON l.id = r.lead_id
WHERE r.tenant_id = sqlc.arg(tenant_id)::text::uuid AND r.state = 'pending' ORDER BY r.due_at, r.id LIMIT 50;

-- name: SeedHomeLeads :exec
INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, city, created_at)
SELECT left(encode(sha256(convert_to('hl' || c.id || g, 'UTF8')), 'hex'), 32)::uuid, c.id, 'interested', 'warm', 'Store ' || g, '+9196' || lpad(g::text, 8, '0'), 'Pune', sqlc.arg(now)::timestamptz - interval '400 days'
FROM (SELECT sqlc.arg(tenant_id)::text::uuid AS id, 2000 AS leads, 40 AS members UNION ALL SELECT left(encode(sha256(convert_to('ho' || k, 'UTF8')), 'hex'), 32)::uuid, 200, 2 FROM generate_series(1, 20) k) c
CROSS JOIN LATERAL generate_series(1, c.leads) g;

-- name: SeedHomeReminders :exec
INSERT INTO crm.reminders (id, tenant_id, lead_id, assigned_to_membership_id, created_by_membership_id, type, state, due_at, notes,
                           sent_at, marked_sent_by_membership_id, created_at)
SELECT gen_random_uuid(), c.id, left(encode(sha256(convert_to('hl' || c.id || (1 + (g * 7) % c.leads), 'UTF8')), 'hex'), 32)::uuid, left(encode(sha256(convert_to('hm' || c.id || m, 'UTF8')), 'hex'), 32)::uuid, left(encode(sha256(convert_to('hm' || c.id || m, 'UTF8')), 'hex'), 32)::uuid,
       'manual', CASE WHEN g % 4 = 0 THEN 'pending' ELSE 'sent' END,
       CASE WHEN g % 4 = 0 THEN sqlc.arg(now)::timestamptz - interval '60 days' + (g / 4) * interval '21 hours 36 minutes'
            ELSE sqlc.arg(now)::timestamptz - interval '330 days' + g * interval '19 hours' END, 'call',
       CASE WHEN g % 4 <> 0 THEN sqlc.arg(now)::timestamptz - interval '1 day' END, CASE WHEN g % 4 <> 0 THEN left(encode(sha256(convert_to('hm' || c.id || m, 'UTF8')), 'hex'), 32)::uuid END,
       sqlc.arg(now)::timestamptz - interval '400 days'
FROM (SELECT sqlc.arg(tenant_id)::text::uuid AS id, 2000 AS leads, 40 AS members UNION ALL SELECT left(encode(sha256(convert_to('ho' || k, 'UTF8')), 'hex'), 32)::uuid, 200, 2 FROM generate_series(1, 20) k) c
CROSS JOIN LATERAL generate_series(1, c.members) m CROSS JOIN LATERAL generate_series(1, 400) g;

-- name: PgIndexDef :one
SELECT indexdef::text FROM pg_indexes WHERE schemaname = 'crm' AND indexname = sqlc.arg(indexname)::text;

-- name: CountLockWaiters :one
SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock' AND query LIKE '%' || sqlc.arg(pattern)::text || '%' AND pid <> pg_backend_pid();

-- name: SeedLeadOwned :exec
UPDATE crm.crm_leads SET assignee_membership_id = gen_random_uuid() WHERE id = sqlc.arg(id)::text::uuid;

-- name: SeedLeadPendingOwnerMobile :exec
UPDATE crm.crm_leads SET pending_owner_mobile = '9829000121' WHERE id = sqlc.arg(id)::text::uuid;

-- name: SeedLeadPendingOwnerEmail :exec
UPDATE crm.crm_leads SET pending_owner_email = 'Rep@Owner.test' WHERE id = sqlc.arg(id)::text::uuid;

-- name: SeedCustomerLeads :exec
INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, import_id, source_key, import_kind, operator_person_id, created_at)
SELECT gen_random_uuid(), left(encode(sha256(convert_to('cu' || (g % 6), 'UTF8')), 'hex'), 32)::uuid,
       CASE WHEN g > 59400 THEN 'converted' ELSE 'new' END, 'warm', 'Lead ' || g,
       CASE WHEN g > 59400 AND g % 2 = 0 THEN NULL ELSE '+9196' || lpad(g::text, 8, '0') END,
       CASE WHEN g > 59400 THEN left(encode(sha256(convert_to('ci' || (g % 6), 'UTF8')), 'hex'), 32)::uuid END,
       CASE WHEN g > 59400 THEN 'k' || g END,
       CASE WHEN g > 59400 THEN 'customers' END,
       CASE WHEN g > 59400 THEN left(encode(sha256(convert_to('co', 'UTF8')), 'hex'), 32)::uuid END,
       now() - (g || ' minutes')::interval
FROM generate_series(1, 60000) g;

-- name: SeedPhoneLeads :exec
INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, created_at)
SELECT gen_random_uuid(), left(encode(sha256(convert_to(sqlc.arg(prefix)::text || (g % 6), 'UTF8')), 'hex'), 32)::uuid, 'new', 'warm', 'Phone Lead ' || g,
       '+9197' || lpad((g % 100000000)::text, 8, '0'), now() - (g || ' minutes')::interval
FROM generate_series(1, 60000) g;

-- name: SeedPoolLeads :exec
INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, assignee_membership_id, created_at)
SELECT gen_random_uuid(), left(encode(sha256(convert_to('pt' || (g % 6), 'UTF8')), 'hex'), 32)::uuid, 'new', 'warm', 'Pool Lead ' || g, '+9198' || lpad(g::text, 8, '0'),
       CASE WHEN g % 5 = 0 THEN NULL ELSE left(encode(sha256(convert_to('pa' || (g % 40), 'UTF8')), 'hex'), 32)::uuid END,
       now() - (g || ' minutes')::interval
FROM generate_series(1, 60000) g;

-- name: SeedManualLeads :exec
INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, source_purchase_id, assignee_membership_id, created_at)
SELECT gen_random_uuid(), left(encode(sha256(convert_to('ms' || (g % 6), 'UTF8')), 'hex'), 32)::uuid, 'new', 'warm', 'Lead ' || g, '+9197' || lpad(g::text, 8, '0'),
       CASE WHEN g % 6 = 5 OR g % 334 = 0 THEN NULL ELSE gen_random_uuid() END,
       left(encode(sha256(convert_to('ma' || (g % 40), 'UTF8')), 'hex'), 32)::uuid, now() - (g || ' minutes')::interval
FROM generate_series(1, 60000) g;

-- name: SeedImportedSliceLeads :exec
INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, source_purchase_id, import_id, source_key, import_kind, operator_person_id, assignee_membership_id, created_at)
SELECT gen_random_uuid(), left(encode(sha256(convert_to(sqlc.arg(tag)::text || (g % 6), 'UTF8')), 'hex'), 32)::uuid,
       CASE WHEN g % 10 = 0 THEN 'interested' ELSE 'new' END, 'warm', 'Lead ' || g, '+9198' || lpad(g::text, 8, '0'),
       CASE WHEN g % 10 = 0 THEN NULL ELSE gen_random_uuid() END,
       CASE WHEN g % 10 = 0 THEN left(encode(sha256(convert_to('ii' || (g % 6), 'UTF8')), 'hex'), 32)::uuid END,
       CASE WHEN g % 10 = 0 THEN 'k' || g END,
       CASE WHEN g % 10 = 0 THEN 'leads' END,
       CASE WHEN g % 10 = 0 THEN left(encode(sha256(convert_to('io', 'UTF8')), 'hex'), 32)::uuid END,
       CASE WHEN g % 10 = 0 THEN
            CASE sqlc.arg(owners)::text
                 WHEN 'eight' THEN left(encode(sha256(convert_to('ia' || ((g / 10) % 8), 'UTF8')), 'hex'), 32)::uuid
                 WHEN 'skewed' THEN CASE WHEN (g / 10) % 10 < 8 THEN left(encode(sha256(convert_to('ia0', 'UTF8')), 'hex'), 32)::uuid ELSE left(encode(sha256(convert_to('ia' || ((g / 10) % 30), 'UTF8')), 'hex'), 32)::uuid END
                 ELSE left(encode(sha256(convert_to('ia' || ((g / 30) % 60), 'UTF8')), 'hex'), 32)::uuid END
       END,
       now() - (g || ' minutes')::interval
FROM generate_series(1, 60000) g;

-- name: SeedImportedLeadsOwnedByCreator :exec
UPDATE crm.crm_leads SET assignee_membership_id = created_by_membership_id WHERE tenant_id = sqlc.arg(tenant_id)::text::uuid;

-- name: SeedBatchLeads :exec
INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, source_purchase_id, assignee_membership_id, created_at)
SELECT left(encode(sha256(convert_to(sqlc.arg(seed)::text || 'lead' || g, 'UTF8')), 'hex'), 32)::uuid, left(encode(sha256(convert_to(sqlc.arg(seed)::text || (g % 6), 'UTF8')), 'hex'), 32)::uuid, 'new', 'warm', 'Lead ' || g, '+9196' || lpad(g::text, 8, '0'),
       gen_random_uuid(), left(encode(sha256(convert_to(sqlc.arg(seed)::text || 'assignee' || (g % 40), 'UTF8')), 'hex'), 32)::uuid, now() - (g || ' minutes')::interval
FROM generate_series(1, 60000) g;

-- name: SeedBatchHistory :exec
INSERT INTO crm.assignment_history (id, tenant_id, lead_id, previous_assignee_membership_id, assignee_membership_id, assigned_by_membership_id, reason, assigned_at, batch_id)
SELECT gen_random_uuid(), left(encode(sha256(convert_to(sqlc.arg(seed)::text || (g % 6), 'UTF8')), 'hex'), 32)::uuid, left(encode(sha256(convert_to(sqlc.arg(seed)::text || 'lead' || g, 'UTF8')), 'hex'), 32)::uuid, NULL, left(encode(sha256(convert_to(sqlc.arg(seed)::text || 'assignee' || (g % 40), 'UTF8')), 'hex'), 32)::uuid,
       left(encode(sha256(convert_to(sqlc.arg(seed)::text || 'admin', 'UTF8')), 'hex'), 32)::uuid, 'assigned', now() - (g || ' minutes')::interval,
       CASE WHEN g % 6 = 0 AND g % 30 = 0 THEN left(encode(sha256(convert_to(sqlc.arg(seed)::text || 'handover', 'UTF8')), 'hex'), 32)::uuid
            WHEN g % 6 = 1 AND g % 600 = 1 THEN left(encode(sha256(convert_to(sqlc.arg(seed)::text || 'handover', 'UTF8')), 'hex'), 32)::uuid
            WHEN g % 3 = 0 THEN left(encode(sha256(convert_to(sqlc.arg(seed)::text || 'bulk' || (g / 300), 'UTF8')), 'hex'), 32)::uuid END
FROM generate_series(1, 60000) g;

-- name: SeedHandoverLeads :exec
INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, source_purchase_id, assignee_membership_id, created_at)
SELECT left(encode(sha256(convert_to(sqlc.arg(seed)::text || 'lead' || g, 'UTF8')), 'hex'), 32)::uuid, left(encode(sha256(convert_to(sqlc.arg(seed)::text || (g % 6), 'UTF8')), 'hex'), 32)::uuid, 'new', 'warm', 'Lead ' || g, '+9195' || lpad(g::text, 8, '0'),
       gen_random_uuid(), left(encode(sha256(convert_to(sqlc.arg(seed)::text || 'assignee' || (g % 40), 'UTF8')), 'hex'), 32)::uuid, now() - (g || ' minutes')::interval
FROM generate_series(1, 60000) g;

-- name: SeedHandoverHistory :exec
INSERT INTO crm.assignment_history (id, tenant_id, lead_id, previous_assignee_membership_id, assignee_membership_id, assigned_by_membership_id, reason, assigned_at, batch_id)
SELECT gen_random_uuid(), left(encode(sha256(convert_to(sqlc.arg(seed)::text || (g % 6), 'UTF8')), 'hex'), 32)::uuid, left(encode(sha256(convert_to(sqlc.arg(seed)::text || 'lead' || g, 'UTF8')), 'hex'), 32)::uuid,
       CASE WHEN (g % 6 = 0 AND g % 30 = 0) OR (g % 6 = 1 AND g % 600 = 1) THEN left(encode(sha256(convert_to(sqlc.arg(seed)::text || 'leaver', 'UTF8')), 'hex'), 32)::uuid END,
       left(encode(sha256(convert_to(sqlc.arg(seed)::text || 'assignee' || (g % 40), 'UTF8')), 'hex'), 32)::uuid, left(encode(sha256(convert_to(sqlc.arg(seed)::text || 'admin', 'UTF8')), 'hex'), 32)::uuid, 'assigned', now() - (g || ' minutes')::interval,
       CASE WHEN (g % 6 = 0 AND g % 30 = 0) OR (g % 6 = 1 AND g % 600 = 1) THEN left(encode(sha256(convert_to(sqlc.arg(seed)::text || 'handover', 'UTF8')), 'hex'), 32)::uuid END
FROM generate_series(1, 60000) g;

-- name: SeedHandoverReminders :exec
INSERT INTO crm.reminders (id, tenant_id, lead_id, assigned_to_membership_id, type, state, due_at, created_at)
SELECT gen_random_uuid(), left(encode(sha256(convert_to(sqlc.arg(seed)::text || (g % 6), 'UTF8')), 'hex'), 32)::uuid, left(encode(sha256(convert_to(sqlc.arg(seed)::text || 'lead' || g, 'UTF8')), 'hex'), 32)::uuid,
       CASE WHEN g % 100 = 0 THEN left(encode(sha256(convert_to(sqlc.arg(seed)::text || 'leaver', 'UTF8')), 'hex'), 32)::uuid ELSE left(encode(sha256(convert_to(sqlc.arg(seed)::text || 'assignee' || (g % 40), 'UTF8')), 'hex'), 32)::uuid END,
       'manual', 'pending', now() + (g || ' minutes')::interval, now()
FROM generate_series(1, 30000) g;

-- name: SeedDirectoryLeads :exec
INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, assignee_membership_id, created_at)
SELECT gen_random_uuid(), left(encode(sha256(convert_to('dt' || (g % 6), 'UTF8')), 'hex'), 32)::uuid, 'new', 'warm', 'Store ' || left(encode(sha256(convert_to(g::text, 'UTF8')), 'hex'), 32),
       '+9197' || lpad(g::text, 8, '0'), left(encode(sha256(convert_to('dm' || (g % 300), 'UTF8')), 'hex'), 32)::uuid, now() - (g || ' minutes')::interval
FROM generate_series(1, 300000) g;

-- name: SeedDirectoryPool :exec
INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, created_at)
SELECT gen_random_uuid(), left(encode(sha256(convert_to('dt0', 'UTF8')), 'hex'), 32)::uuid, 'new', 'warm', 'Pool ' || left(encode(sha256(convert_to(g::text, 'UTF8')), 'hex'), 32), '+9196' || lpad(g::text, 8, '0'), now() - (g || ' seconds')::interval
FROM generate_series(1, 5000) g;

-- name: NewestLeadIDsOf :many
SELECT id::text FROM crm.crm_leads WHERE tenant_id = sqlc.arg(tenant_id)::text::uuid ORDER BY created_at DESC LIMIT 50;

-- name: SeedNameSearchLeads :exec
INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, created_at, assignee_membership_id)
SELECT gen_random_uuid(), sqlc.arg(tenant_id)::text::uuid, 'new', 'warm',
       CASE WHEN g > 2497 THEN 'Rare ' || g WHEN g <= 3 THEN 'Bulk mine ' || g WHEN g <= 1500 THEN 'Bulk ' || g ELSE 'Other ' || g END,
       '+9198' || lpad(g::text, 8, '0'), now() - (g || ' minutes')::interval,
       CASE WHEN g <= 3 THEN sqlc.arg(mine)::text::uuid END
FROM generate_series(1, 2500) g;

-- name: SeedLastContactedLeads :exec
INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, created_at, last_contacted_at)
SELECT gen_random_uuid(), sqlc.arg(tenant_id)::text::uuid, 'new', 'warm', CASE WHEN g % 240 = 0 THEN 'Pick ' || g ELSE 'Other ' || g END,
       '+9198' || lpad(g::text, 8, '0'), now() - (g || ' minutes')::interval,
       CASE WHEN g <= 1440 THEN date_trunc('minute', now()) - ((g / 10) || ' hours')::interval END
FROM generate_series(1, 2400) g;

-- name: PickLeadsLastContactedDesc :many
SELECT id::text FROM crm.crm_leads WHERE tenant_id = sqlc.arg(tenant_id)::text::uuid AND contact_name LIKE 'Pick%' ORDER BY last_contacted_at DESC NULLS LAST, id DESC;

-- name: PickLeadsLastContactedAsc :many
SELECT id::text FROM crm.crm_leads WHERE tenant_id = sqlc.arg(tenant_id)::text::uuid AND contact_name LIKE 'Pick%' ORDER BY last_contacted_at ASC NULLS FIRST, id ASC;

-- name: SeedTwentyMemberLeads :exec
INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, created_at, assignee_membership_id)
SELECT gen_random_uuid(), sqlc.arg(tenant_id)::text::uuid, 'new', 'warm', 'Lead ' || g, '+9198' || lpad(g::text, 8, '0'), now() - (g || ' minutes')::interval,
       left(encode(sha256(convert_to(sqlc.arg(tenant_id)::text || (g % 20), 'UTF8')), 'hex'), 32)::uuid
FROM generate_series(1, 2000) g;

-- name: SeedNullContactedLeads :exec
INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, created_at, last_contacted_at)
SELECT gen_random_uuid(), sqlc.arg(tenant_id)::text::uuid, 'new', 'warm', CASE WHEN g > sqlc.arg(nulls)::int AND g % 10 = 0 THEN 'Pick ' || g ELSE 'Other ' || g END, '+9198' || lpad(g::text, 8, '0'), now() - (g || ' minutes')::interval,
       CASE WHEN g > sqlc.arg(nulls)::int THEN now() - (g || ' hours')::interval END
FROM generate_series(1, sqlc.arg(nulls)::int + 100) g;

-- name: SeedMergedNoteLeads :exec
-- The leads SeedNotes' notes belong to, two of them merged into lead 20 (all three in company 0).
INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, merged_into_id, created_at)
SELECT left(encode(sha256(convert_to('nl' || g, 'UTF8')), 'hex'), 32)::uuid, left(encode(sha256(convert_to('nt' || (g % 20), 'UTF8')), 'hex'), 32)::uuid,
       CASE WHEN g IN (40, 60) THEN 'merged' ELSE 'new' END, 'warm', 'Store ' || g, '+9194' || lpad(g::text, 8, '0'),
       CASE WHEN g IN (40, 60) THEN left(encode(sha256(convert_to('nl20', 'UTF8')), 'hex'), 32)::uuid END, now()
FROM generate_series(0, 1999) g;

-- name: SeedNotes :exec
INSERT INTO crm.lead_notes (id, tenant_id, lead_id, body, created_by_membership_id, created_at)
SELECT gen_random_uuid(), left(encode(sha256(convert_to('nt' || (g % 20), 'UTF8')), 'hex'), 32)::uuid, left(encode(sha256(convert_to('nl' || (g % 2000), 'UTF8')), 'hex'), 32)::uuid, 'a note',
       left(encode(sha256(convert_to('nm' || (g % 7), 'UTF8')), 'hex'), 32)::uuid, now() - (g || ' minutes')::interval
FROM generate_series(1, 40000) g;

-- name: SeedMinePagingReminders :exec
INSERT INTO crm.reminders (id, tenant_id, lead_id, assigned_to_membership_id, responsible_membership_id, type, state, due_at, created_at)
SELECT left(encode(sha256(convert_to('mp-r' || k, 'UTF8')), 'hex'), 32)::uuid, left(encode(sha256(convert_to('mp', 'UTF8')), 'hex'), 32)::uuid, left(encode(sha256(convert_to('mp-l' || k, 'UTF8')), 'hex'), 32)::uuid,
       CASE WHEN k <= 5 OR k >= 11 THEN left(encode(sha256(convert_to('mp-member', 'UTF8')), 'hex'), 32)::uuid ELSE left(encode(sha256(convert_to('mp-leaver', 'UTF8')), 'hex'), 32)::uuid END,
       CASE WHEN k >= 6 THEN left(encode(sha256(convert_to('mp-member', 'UTF8')), 'hex'), 32)::uuid END,
       'manual', 'pending', now() + (k * 2 || ' minutes')::interval, now()
FROM generate_series(1, 13) k;

-- name: SeedLeadsOfADueScanLost :exec
UPDATE crm.crm_leads SET stage = 'lost', lost_reason = 'x', lost_at = now()
WHERE tenant_id IN (SELECT left(encode(sha256(convert_to('dt' || g, 'UTF8')), 'hex'), 32)::uuid FROM generate_series(0, 5) g) AND abs(hashtext(id::text)) % 10 = 0;

-- name: InsertSeedLead :exec
INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, city, district, state_code,
                           pincode, gstin, has_gst, created_at, last_contacted_at, next_follow_up_at, assignee_membership_id, converted_at)
VALUES (sqlc.arg(id)::text::uuid, sqlc.arg(tenant_id)::text::uuid, sqlc.arg(stage)::text, sqlc.arg(temperature)::text, sqlc.arg(contact_name)::text,
        sqlc.narg(phone_e164)::text, sqlc.arg(city)::text, sqlc.arg(district)::text, NULLIF(sqlc.arg(state_code)::text, ''),
        sqlc.arg(pincode)::text, NULLIF(sqlc.arg(gstin)::text, ''), sqlc.arg(has_gst)::boolean, sqlc.arg(created_at)::timestamptz,
        sqlc.narg(last_contacted_at)::timestamptz, sqlc.narg(next_follow_up_at)::timestamptz, sqlc.narg(assignee)::text::uuid, sqlc.narg(converted_at)::timestamptz);

-- name: SeedLeadReadsOf :one
SELECT last_contacted_at, next_follow_up_at FROM crm.crm_leads WHERE id = sqlc.arg(id)::text::uuid;

-- name: SeedMoveReminderToLead :exec
UPDATE crm.reminders SET lead_id = sqlc.arg(lead_id)::text::uuid WHERE id = sqlc.arg(id)::text::uuid;

-- name: SeedLeadLost :exec
UPDATE crm.crm_leads SET stage = 'lost', lost_reason = 'x', lost_at = now() WHERE id = sqlc.arg(id)::text::uuid;

-- name: SeedLeadConverted :exec
UPDATE crm.crm_leads SET stage = 'converted', converted_at = now(), converted_by_membership_id = sqlc.arg(by)::text::uuid WHERE id = sqlc.arg(id)::text::uuid;

-- name: SeedLeadAssignee :exec
UPDATE crm.crm_leads SET assignee_membership_id = sqlc.arg(assignee)::text::uuid WHERE id = sqlc.arg(id)::text::uuid;

-- name: SeedReminderAssignee :exec
UPDATE crm.reminders SET assigned_to_membership_id = sqlc.arg(assignee)::text::uuid WHERE id = sqlc.arg(id)::text::uuid;

-- name: SeedRemindersResponsible :exec
UPDATE crm.reminders SET responsible_membership_id = sqlc.arg(responsible)::text::uuid WHERE id = ANY(sqlc.arg(ids)::text[]::uuid[]);

-- name: SeedLockReminder :exec
SELECT 1 FROM crm.reminders WHERE id = sqlc.arg(id)::text::uuid FOR UPDATE;

-- name: SeedPendingReminder :exec
INSERT INTO crm.reminders (id, tenant_id, lead_id, assigned_to_membership_id, type, state, due_at, created_at)
VALUES (sqlc.arg(id)::text::uuid, sqlc.arg(tenant_id)::text::uuid, sqlc.arg(lead_id)::text::uuid, sqlc.arg(assignee)::text::uuid, 'manual', 'pending', now(), now());

-- name: SeedReminderHistory :exec
INSERT INTO crm.reminder_assignment_history
    (id, tenant_id, reminder_id, lead_id, previous_assignee_membership_id, assignee_membership_id, assigned_by_membership_id, assigned_at)
VALUES (gen_random_uuid(), sqlc.arg(tenant_id)::text::uuid, sqlc.arg(reminder_id)::text::uuid, sqlc.arg(lead_id)::text::uuid,
        sqlc.arg(who)::text::uuid, sqlc.arg(who)::text::uuid, sqlc.arg(who)::text::uuid, now());

-- name: SeedActorHistory :exec
INSERT INTO crm.assignment_history (id, tenant_id, lead_id, assignee_membership_id, assigned_by_membership_id, act_operator_id, assigned_at)
VALUES (sqlc.arg(id)::text::uuid, sqlc.arg(tenant_id)::text::uuid, sqlc.arg(lead_id)::text::uuid, sqlc.arg(assignee)::text::uuid,
        sqlc.narg(assigned_by)::text::uuid, sqlc.narg(operator)::text::uuid, now());

-- name: SeedLookupPhoneLeads :exec
INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, created_at)
SELECT gen_random_uuid(), left(encode(sha256(convert_to(sqlc.arg(prefix)::text || (g % 6), 'UTF8')), 'hex'), 32)::uuid, 'new', 'warm', 'Phone Lead ' || g,
       '+9198' || lpad((g % 100000000)::text, 8, '0'), now() - (g || ' minutes')::interval
FROM generate_series(1, 60000) g;

-- name: SeedReportLead :exec
INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, assignee_membership_id, created_at)
VALUES (@id, @tenant_id, 'new', 'hot', 'Asha Medicals', @phone, @assignee, @created_at);

-- name: SeedReportLeadContacted :exec
UPDATE crm.crm_leads SET stage = 'contacted' WHERE id = @id;

-- name: SeedReportLeadLost :exec
UPDATE crm.crm_leads SET stage = 'lost', lost_at = @lost_at, lost_by_membership_id = @lost_by WHERE id = @id;

-- name: SeedReportCall :exec
INSERT INTO crm.call_logs (id, tenant_id, lead_id, outcome, logged_by_membership_id, logged_at)
VALUES (gen_random_uuid(), @tenant_id, @lead_id, @outcome, @logged_by, @logged_at);
