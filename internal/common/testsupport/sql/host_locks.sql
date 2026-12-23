-- Lock and deadlock probes of the wired http tests (pg_stat_* views, stubbed in schema/pg_stat_stubs.sql). Test support only.

-- name: DatabaseDeadlocks :one
SELECT deadlocks FROM pg_stat_database WHERE datname = current_database();

-- name: CountMembershipLoginLockWaiters :one
SELECT count(*) FROM pg_stat_activity
WHERE datname = current_database() AND wait_event_type = 'Lock' AND pid <> sqlc.arg(holder)::int AND query LIKE '%membership_logins%';

-- name: CountAnyLockWaiters :one
SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock';
