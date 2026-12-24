-- Lock and deadlock probes of the wired http tests (pg_stat_* views, stubbed in schema/pg_stat_stubs.sql). Test support only.

-- name: CountAnyLockWaiters :one
SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock';
