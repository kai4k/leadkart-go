-- Test-support statements of the identity adapters' integration tests (named from the tests that run
-- them, called from the seedtest package, never from production code). The bulk seeds run as the schema
-- owner on a session with session_replication_role = replica (no foreign keys: the rows are planner
-- statistics, not a graph); the reads look at what a table holds, which no repository exposes.

-- name: SeedAuditActorFeedMembership :exec
INSERT INTO identity.tenant_memberships (id, person_id, tenant_id, status, joined_at)
VALUES (sqlc.arg(id)::uuid, sqlc.arg(person_id)::uuid, sqlc.arg(tenant_id)::uuid, 'active', now());

-- name: SeedAuditActorFeedMemberships :exec
-- 3,000 members of thirty companies.
INSERT INTO identity.tenant_memberships (id, person_id, tenant_id, status, joined_at)
SELECT gen_random_uuid(), gen_random_uuid(), md5('af' || (g % 30 + 1))::uuid, 'active', now() FROM generate_series(1, 3000) g;

-- name: SeedAuditActorFeedCompanyEntries :exec
-- 30,000 rows of thirty companies, 3,000 acting persons.
INSERT INTO common.audit_log_entry (id, action, user_id, tenant_id, occurred_at_utc, duration_ms, succeeded, payload)
SELECT gen_random_uuid(), 'crm.lead.assigned.v1', md5('afm' || (g % 3000))::uuid, md5('af' || (g % 30 + 1))::uuid,
       now() - (g || ' minutes')::interval, 1, true, '{}'::jsonb
FROM generate_series(1, 30000) g;

-- name: SeedAuditActorFeedGatedCompanyEntries :exec
-- 3,000 rows of the gated company, a thirtieth of them by the asked person.
INSERT INTO common.audit_log_entry (id, action, user_id, tenant_id, occurred_at_utc, duration_ms, succeeded, payload)
SELECT gen_random_uuid(), 'crm.lead.assigned.v1',
       CASE WHEN g % 30 = 0 THEN sqlc.arg(person_id)::uuid ELSE md5('afa' || (g % 30))::uuid END, sqlc.arg(tenant_id)::uuid,
       now() - (g || ' minutes')::interval, 1, true, '{}'::jsonb
FROM generate_series(1, 3000) g;

-- name: SeedLoginDeviceFailureRows :exec
-- 60,000 browsers' counter rows, a sixth of them dead (their window ended long ago).
INSERT INTO identity.login_device_failures (membership_id, device_key, failed_count, last_failed_at)
SELECT md5('dpl' || (g % 500))::uuid, sha256(('dpk' || g)::bytea), 1,
       CASE WHEN g % 6 = 0 THEN now() - interval '40 days' ELSE now() - interval '2 minutes' END
FROM generate_series(1, 60000) g;

-- name: SeedLoginDeviceTrustRows :exec
-- 60,000 browsers' trust rows, a sixth of them last renewed over 180 days ago.
INSERT INTO identity.login_device_trust (membership_id, device_key, password_set_at, trusted_at)
SELECT md5('dpl' || (g % 500))::uuid, sha256(('dpt' || g)::bytea), now() - interval '300 days',
       CASE WHEN g % 6 = 0 THEN now() - interval '200 days' ELSE now() - interval '2 days' END
FROM generate_series(1, 60000) g;

-- name: SeedHomePersons :exec
-- A company of 3,000 persons beside twenty of 200.
INSERT INTO identity.persons (id, email, first_name, last_name, created_at)
SELECT md5('hp' || c.k || '-' || g)::uuid, 'hp' || c.k || '-' || g || '@home.test', 'First' || g, 'Last', now()
FROM (SELECT 0 AS k, 3000 AS n UNION ALL SELECT k, 200 FROM generate_series(1, 20) k) c CROSS JOIN LATERAL generate_series(1, c.n) g;

-- name: SeedHomeMemberships :exec
-- Their memberships, a tenth of the asked company's inactive.
INSERT INTO identity.tenant_memberships (id, person_id, tenant_id, status, joined_at)
SELECT md5('hm' || c.k || '-' || g)::uuid, md5('hp' || c.k || '-' || g)::uuid, c.tid,
       CASE WHEN g % 10 = 0 THEN 'inactive' ELSE 'active' END, now() - (g || ' minutes')::interval
FROM (SELECT 0 AS k, 3000 AS n, sqlc.arg(tenant_id)::uuid AS tid UNION ALL SELECT k, 200, md5('ht' || k)::uuid FROM generate_series(1, 20) k) c
CROSS JOIN LATERAL generate_series(1, c.n) g;

-- name: SeedMembershipReportsTo :exec
-- A reporting line written past the guard trigger (replica session): a loop no command can store.
UPDATE identity.tenant_memberships SET reports_to = sqlc.arg(reports_to)::uuid WHERE id = sqlc.arg(id)::uuid;

-- name: ReadLoginDeviceFailureRow :one
SELECT failed_count, last_failed_at, locked_until
FROM   identity.login_device_failures
WHERE  membership_id = sqlc.arg(membership_id)::uuid AND device_key = sqlc.arg(device_key)::bytea;

-- name: ReadLoginDeviceFailureKeys :many
SELECT device_key FROM identity.login_device_failures WHERE membership_id = sqlc.arg(membership_id)::uuid;

-- name: CountLoginDeviceFailureRows :one
SELECT count(*) FROM identity.login_device_failures WHERE membership_id = sqlc.arg(membership_id)::uuid;

-- name: CountLoginDeviceTrustRows :one
SELECT count(*) FROM identity.login_device_trust WHERE membership_id = sqlc.arg(membership_id)::uuid;

-- name: ListLoginDeviceFailureColumns :many
SELECT column_name::text FROM information_schema.columns
WHERE table_schema = 'identity' AND table_name = 'login_device_failures' ORDER BY ordinal_position;

-- name: ReadEmailChangeRequestsDeletePrivilege :one
SELECT has_table_privilege(sqlc.arg(role_name)::text, 'identity.email_change_requests', 'DELETE')::boolean;

-- name: ListPhantomLoginFailureRowsAt :many
-- The rows counted once at one instant, as the table stores them.
SELECT key, row_to_json(t)::text AS row_json FROM identity.login_phantom_failures t
WHERE last_failed_at = sqlc.arg(last_failed_at)::timestamptz AND failed_count = 1;

-- name: CountPhantomLoginFailureRows :one
SELECT count(*) FROM identity.login_phantom_failures;
