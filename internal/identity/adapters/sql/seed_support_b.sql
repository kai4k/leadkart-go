-- Test-support statements of the identity adapters' integration tests (second set: the handover,
-- oldest-pending, holder and reporting-tree gates, the identitytest fixtures and a few constraint
-- probes). Named from the tests that run them and called from the seedtest package, never from
-- production code. The bulk seeds run as the schema owner on a replica session (no foreign keys:
-- the rows are planner statistics, not a graph).

-- name: SeedLatestHandovers :exec
-- 20 companies x 1,500 handovers over 1,000 members each (a few left twice).
INSERT INTO identity.member_handovers (id, tenant_id, membership_id, created_by_membership_id, reason, work_to, created_at)
SELECT md5('hh' || g)::uuid, md5('hx' || (g % 20))::uuid, md5('hm' || (g % 20) || '-' || (g % 1000))::uuid,
       md5('ha' || (g % 20))::uuid, 'Left', 'manager', now() - (g || ' minutes')::interval
FROM generate_series(1, 30000) g;

-- name: SeedLatestHandoverRetries :exec
-- One hand-over in ten was retried once.
INSERT INTO identity.member_handover_retries (id, handover_id, tenant_id, created_by_membership_id, created_at)
SELECT md5('hr' || g)::uuid, md5('hh' || g)::uuid, md5('hx' || (g % 20))::uuid, md5('ha' || (g % 20))::uuid, now()
FROM generate_series(1, 30000) g WHERE g % 10 = 0;

-- name: SeedLatestHandoverResults :exec
INSERT INTO identity.member_handover_results (handover_id, tenant_id, kind, chosen, assigned, remaining, created_at)
SELECT md5('hh' || g)::uuid, md5('hx' || (g % 20))::uuid, k, 'manager', 3, 0, now()
FROM generate_series(1, 30000) g, unnest(ARRAY['leads', 'tasks']) AS k;

-- name: SeedOldestPendingRequests :exec
-- The company: 3,300 requests, a tenth of them decided, one per member.
INSERT INTO identity.permission_requests (id, tenant_id, requester_membership_id, permission_constant, duration_days, reason, state, created_at, updated_at)
SELECT md5('opc' || g)::uuid, sqlc.arg(tenant_id)::uuid, md5('opcm' || g)::uuid, 'crm.leads.read', 7, 'needed for the quarterly close',
       CASE WHEN g % 10 = 0 THEN 'approved' ELSE 'pending' END, now() - (g || ' minutes')::interval, now()
FROM generate_series(1, 3300) g;

-- name: SeedOldestPendingOtherRequests :exec
-- Twenty other companies of 3,000.
INSERT INTO identity.permission_requests (id, tenant_id, requester_membership_id, permission_constant, duration_days, reason, state, created_at, updated_at)
SELECT md5('opo' || g)::uuid, md5('opot' || (g % 20))::uuid, md5('opom' || g)::uuid, 'crm.leads.read', 7, 'needed for the quarterly close',
       'pending', now() - (g || ' minutes')::interval, now()
FROM generate_series(1, 60000) g;

-- name: SeedOldestPendingMemberships :exec
-- The company's people: 3,000 members, 40 of them report to the manager.
INSERT INTO identity.tenant_memberships (id, person_id, tenant_id, status, joined_at, reports_to)
SELECT md5('opcm' || g)::uuid, md5('opcp' || g)::uuid, sqlc.arg(tenant_id)::uuid, 'active', now(),
       CASE WHEN g <= 40 THEN sqlc.arg(manager_id)::uuid END
FROM generate_series(1, 3000) g;

-- name: SeedOldestPendingRoles :exec
-- The roles of the company and of the twenty others, each carrying a permission array of the size the
-- seeded roles carry. Role (t, k) is md5('opr'||t||'-'||k), t being 'c' for the company, 0..19 else.
INSERT INTO identity.roles (id, tenant_id, name, is_system_default, is_super_admin, hierarchy_level, permissions, created_at, is_active)
SELECT md5('opr' || t || '-' || k)::uuid,
       CASE WHEN t = 'c' THEN sqlc.arg(tenant_id)::uuid ELSE md5('opot' || t)::uuid END,
       (ARRAY['Company Owner', 'Administrator', 'Sales Manager', 'Team Lead', 'Sales Executive', 'Field Trainee'])[k],
       k = 1, false, (ARRAY[0, 10, 20, 30, 50, 60])[k],
       (SELECT jsonb_agg(m || '.' || a) FROM unnest(ARRAY['crm.leads', 'crm.calls', 'crm.reminders', 'orders.orders', 'orders.payments',
               'orders.invoices', 'inventory.catalog', 'inventory.stock', 'dispatch.notes', 'tasks.work_items']) AS m,
               unnest(ARRAY['read', 'read_all', 'create', 'update']) AS a),
       now(), true
FROM (SELECT 'c' AS t UNION ALL SELECT g::text FROM generate_series(0, 19) g) ts, generate_series(1, 6) k;

-- name: SeedOldestPendingCompanyAssignments :exec
-- Every company member holds one role: one in a hundred an Administrator, the rest Sales Executives.
INSERT INTO identity.role_assignments (membership_id, role_id, tenant_id, assigned_at)
SELECT md5('opcm' || g)::uuid, md5('opr' || 'c' || '-' || CASE WHEN g % 100 = 1 THEN 2 ELSE 5 END)::uuid, sqlc.arg(tenant_id)::uuid, now()
FROM generate_series(1, 3000) g;

-- name: SeedOldestPendingOtherAssignments :exec
-- Every requester of the others holds a Sales Executive role.
INSERT INTO identity.role_assignments (membership_id, role_id, tenant_id, assigned_at)
SELECT md5('opom' || g)::uuid, md5('opr' || (g % 20) || '-' || 5)::uuid, md5('opot' || (g % 20))::uuid, now()
FROM generate_series(1, 60000) g;

-- name: SeedHolderRoles :exec
-- 60 companies x 8 roles: role 0 approves discounts at team-lead level, role 1 administers, the rest neither.
INSERT INTO identity.roles (id, tenant_id, name, hierarchy_level, permissions, created_at)
SELECT md5('rkr' || t || '-' || r)::uuid, md5('rk' || t)::uuid, 'Role ' || r,
       CASE r WHEN 0 THEN 30 WHEN 1 THEN 10 ELSE 50 END,
       CASE r WHEN 0 THEN '["orders.discounts.approve"]'::jsonb WHEN 1 THEN '["tenant.admin"]'::jsonb ELSE '["orders.quotations.read"]'::jsonb END,
       now()
FROM generate_series(0, 59) t, generate_series(0, 7) r;

-- name: SeedHolderMemberships :exec
INSERT INTO identity.tenant_memberships (id, person_id, tenant_id, status, joined_at)
SELECT md5('rkm' || g)::uuid, md5('rkp' || g)::uuid, md5('rk' || (g % 60))::uuid,
       CASE WHEN g % 7 = 0 THEN 'left' ELSE 'active' END, now()
FROM generate_series(1, 36000) g;

-- name: SeedHolderAssignments :exec
INSERT INTO identity.role_assignments (membership_id, role_id, tenant_id, assigned_at)
SELECT md5('rkm' || g)::uuid, md5('rkr' || (g % 60) || '-' || ((g / 60) % 8))::uuid, md5('rk' || (g % 60))::uuid, now()
FROM generate_series(1, 36000) g;

-- name: SeedHolderOverrides :exec
-- One member in thirteen carries an unrelated grant; in company 0, g=120 is granted the permission until
-- tomorrow, g=180 holds a grant that expired yesterday, g=480 and g=60 have it revoked.
INSERT INTO identity.membership_permission_overrides (membership_id, permission_name, kind, tenant_id, updated_at, expires_at)
SELECT md5('rkm' || g)::uuid, 'orders.quotations.manage', 'granted', md5('rk' || (g % 60))::uuid, now(), NULL
FROM generate_series(1, 36000) g WHERE g % 13 = 0 AND g NOT IN (60, 120, 180, 480)
UNION ALL SELECT md5('rkm120')::uuid, 'orders.discounts.approve', 'granted', md5('rk0')::uuid, now(), now() + interval '1 day'
UNION ALL SELECT md5('rkm180')::uuid, 'orders.discounts.approve', 'granted', md5('rk0')::uuid, now(), now() - interval '1 day'
UNION ALL SELECT md5('rkm480')::uuid, 'orders.discounts.approve', 'revoked', md5('rk0')::uuid, now(), NULL
UNION ALL SELECT md5('rkm60')::uuid, 'orders.discounts.approve', 'revoked', md5('rk0')::uuid, now(), NULL;

-- name: SeedHolderCountMemberships :exec
-- 60 companies x 600 members; every 7th has left.
INSERT INTO identity.tenant_memberships (id, person_id, tenant_id, status, joined_at)
SELECT md5('hm' || g)::uuid, md5('hp' || g)::uuid, md5('ht' || (g % 60))::uuid,
       CASE WHEN g % 7 = 0 THEN 'left' ELSE 'active' END, now()
FROM generate_series(1, 36000) g;

-- name: SeedHolderCountAssignments :exec
-- Two roles each.
INSERT INTO identity.role_assignments (membership_id, role_id, tenant_id, assigned_at)
SELECT md5('hm' || g)::uuid, md5('hr' || (g % 60) || '-' || r)::uuid, md5('ht' || (g % 60))::uuid, now()
FROM generate_series(1, 36000) g, generate_series(1, 2) r;

-- name: SeedMemberPersons :exec
INSERT INTO identity.persons (id, email, first_name, last_name, created_at)
SELECT p, 'seed-' || p || '@http.test', 'Seed', 'Member', now() FROM unnest(sqlc.arg(person_ids)::uuid[]) AS p;

-- name: SeedActiveMembers :exec
INSERT INTO identity.tenant_memberships (id, person_id, tenant_id, status, joined_at)
SELECT s.m, s.p, sqlc.arg(tenant_id)::uuid, 'active', now()
FROM (SELECT unnest(sqlc.arg(member_ids)::uuid[]) AS m, unnest(sqlc.arg(person_ids)::uuid[]) AS p) s;

-- name: SeedMembershipsReportsTo :exec
-- Many reporting lines in one statement: member_ids[i] reports to manager_ids[i].
UPDATE identity.tenant_memberships m SET reports_to = s.mgr
FROM (SELECT unnest(sqlc.arg(member_ids)::uuid[]) AS id, unnest(sqlc.arg(manager_ids)::uuid[]) AS mgr) s WHERE m.id = s.id;

-- name: SeedReportsToGuardOff :exec
ALTER TABLE identity.tenant_memberships DISABLE TRIGGER trg_memberships_reports_to_guard;

-- name: SeedReportsToGuardOn :exec
ALTER TABLE identity.tenant_memberships ENABLE TRIGGER trg_memberships_reports_to_guard;

-- name: SeedMembershipMobile :exec
-- A mobile written past the aggregate, to prove the column's CHECK.
UPDATE identity.tenant_memberships SET mobile = sqlc.arg(mobile)::text WHERE id = sqlc.arg(id)::uuid;

-- name: SeedMembershipMobileSetByAdmin :exec
-- The admin-set flag written past the aggregate, to prove the column's CHECK.
UPDATE identity.tenant_memberships SET mobile_set_by_admin = true WHERE id = sqlc.arg(id)::uuid;

-- name: ReadRefreshTokenXmins :many
-- The xmin system column of a family's token rows: a row that was rewritten gets a new one.
SELECT id::text AS id, xmin::text AS xmin FROM identity.refresh_tokens WHERE family_id = sqlc.arg(family_id)::uuid;

-- name: ReadGUC :one
-- A setting of the session, '' when it was never set.
SELECT coalesce(current_setting(sqlc.arg(name)::text, true), '')::text AS value;

-- name: FailDividingByZero :exec
-- A read that fails on demand: no repository method does.
SELECT 1 / 0;

-- name: SeedSavedViewsBulk :exec
-- 20,000 views of one company, the first 40 of the owner.
INSERT INTO identity.saved_views
    (id, tenant_id, created_by_membership_id, list_key, name, visibility, payload, created_at, updated_at)
SELECT gen_random_uuid(), sqlc.arg(tenant_id)::uuid, CASE WHEN g <= 40 THEN sqlc.arg(owner_id)::uuid ELSE gen_random_uuid() END,
       sqlc.arg(list_key)::text, 'v' || g, 'private', '{}', now(), now()
FROM generate_series(1, 20000) g;

-- name: SeedForeignSavedViewDefault :exec
-- A default naming a view the company does not hold: the foreign key must refuse it.
INSERT INTO identity.saved_view_defaults (tenant_id, created_by_membership_id, list_key, view_id, updated_at)
VALUES (gen_random_uuid(), gen_random_uuid(), sqlc.arg(list_key)::text, sqlc.arg(view_id)::uuid, now());

-- name: CountTenantsBySlug :one
SELECT count(*)::bigint AS tenants FROM identity.tenants WHERE slug = sqlc.arg(slug)::text;

-- name: FixtureEnsureLogin :exec
-- A membership with no login yet is given one (a fresh stamp, no password).
INSERT INTO identity.membership_logins (membership_id, security_stamp, updated_at)
SELECT m.id, gen_random_uuid(), now() FROM identity.tenant_memberships m
WHERE m.person_id = sqlc.arg(person_id)::uuid AND m.tenant_id = sqlc.arg(tenant_id)::uuid
ON CONFLICT (membership_id) DO NOTHING;

-- name: FixtureLoginStamp :one
SELECT l.security_stamp::text AS stamp FROM identity.membership_logins l
JOIN identity.tenant_memberships m ON m.id = l.membership_id
WHERE m.person_id = sqlc.arg(person_id)::uuid AND m.tenant_id = sqlc.arg(tenant_id)::uuid;

-- name: FixtureOpenSession :one
-- The person's current session in the company when it is still open.
SELECT f.id::text AS session_id FROM identity.persons p
JOIN identity.refresh_token_families f ON f.id = (p.current_sessions ->> sqlc.arg(tenant_key)::text)::uuid
WHERE p.id = sqlc.arg(person_id)::uuid AND f.tenant_id = sqlc.arg(tenant_key)::text::uuid AND f.revoked_at IS NULL;

-- name: FixtureOpenNewSession :one
-- A family row, as a sign-in on a device writes, and the person's current session pointing at it.
WITH f AS (
    INSERT INTO identity.refresh_token_families (id, person_id, tenant_id, device_label, created_at, last_used_at)
    VALUES (gen_random_uuid(), sqlc.arg(person_id)::uuid, sqlc.arg(tenant_key)::text::uuid, 'identitytest', now(), now()) RETURNING id)
UPDATE identity.persons
SET    current_sessions = current_sessions || jsonb_build_object(sqlc.arg(tenant_key)::text, (SELECT id::text FROM f))
WHERE  id = sqlc.arg(person_id)::uuid
RETURNING (current_sessions ->> sqlc.arg(tenant_key)::text)::text AS session_id;

-- name: FixtureClearMustChangePassword :execrows
UPDATE identity.membership_logins l
SET    must_change_password = false, temporary_password_expires_at = NULL
FROM   identity.tenant_memberships m JOIN identity.persons p ON p.id = m.person_id
WHERE  m.id = l.membership_id AND p.email = lower(sqlc.arg(email)::text);

-- name: FixtureSetPermissionRequestPermission :execrows
UPDATE identity.permission_requests SET permission_constant = sqlc.arg(permission)::text WHERE id = sqlc.arg(id)::uuid;

-- name: FixtureCountFamilyTokens :one
SELECT count(*)::bigint AS tokens FROM identity.refresh_tokens
WHERE family_id = (SELECT family_id FROM identity.refresh_tokens WHERE token_hash = sqlc.arg(token_hash)::text);

-- name: FixtureRestoreTemporaryPassword :execrows
UPDATE identity.membership_logins SET must_change_password = true, temporary_password_expires_at = sqlc.arg(expires_at)::timestamptz
WHERE membership_id = sqlc.arg(membership_id)::uuid;

-- name: FixtureCountPersonsWithEmail :one
SELECT count(*)::bigint AS persons FROM identity.persons WHERE email = lower(sqlc.arg(email)::text);

-- name: FixtureCountMfaFactors :one
SELECT (count(*) FILTER (WHERE revoked_at IS NULL))::bigint AS live, (count(*) FILTER (WHERE revoked_at IS NOT NULL))::bigint AS revoked
FROM identity.mfa_factors WHERE person_id = sqlc.arg(person_id)::uuid;

-- name: FixtureCountUsedRecoveryCodes :one
SELECT count(*)::bigint AS used FROM identity.mfa_recovery_codes c
JOIN identity.mfa_factors f ON f.id = c.factor_id WHERE f.person_id = sqlc.arg(person_id)::uuid AND c.used_at IS NOT NULL;

-- name: FixtureSettlePassword :execrows
UPDATE identity.membership_logins l
SET    password_set_at = now() - interval '1 hour'
FROM   identity.tenant_memberships m JOIN identity.persons p ON p.id = m.person_id
WHERE  m.id = l.membership_id AND p.email = lower(sqlc.arg(email)::text);
