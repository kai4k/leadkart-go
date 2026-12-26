-- Test-only owner seeds of cmd/worker's boot test: expired rows the retention purge must delete at start.
-- Run as the schema owner (ADR 0004: the tests write no SQL of their own).

-- name: WorkerReplicationRole :exec
-- 'replica' turns foreign-key triggers off for this session: the token family needs no person or tenant.
SELECT set_config('session_replication_role', sqlc.arg(role)::text, false);

-- name: WorkerSeedExpiredInboxRow :exec
INSERT INTO identity.processed_messages (message_id, handler_name, processed_at_utc)
VALUES (gen_random_uuid(), 'old', now() - interval '1 year');

-- name: WorkerSeedDeadFamily :exec
INSERT INTO identity.refresh_token_families (id, person_id, tenant_id, device_label, created_at, last_used_at, revoked_at)
VALUES (sqlc.arg(family_id)::text::uuid, gen_random_uuid(), gen_random_uuid(), 'd',
        now() - interval '1 year', now() - interval '1 year', now() - interval '1 year');

-- name: WorkerSeedExpiredToken :exec
INSERT INTO identity.refresh_tokens (id, family_id, token_hash, generation, issued_at, expires_at)
VALUES (gen_random_uuid(), sqlc.arg(family_id)::text::uuid, 'h', 0, now() - interval '1 year', now() - interval '1 year');

-- name: WorkerExpiredRowsLeft :one
SELECT ((SELECT count(*) FROM identity.processed_messages WHERE handler_name = 'old')
      + (SELECT count(*) FROM identity.refresh_tokens))::bigint AS rows;
