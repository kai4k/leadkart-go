-- pgtest's server administration: databases, roles, advisory locks. lk_ph_* are placeholders; pgtest swaps each for a
-- pgx.Identifier-quoted name (or a quoted literal) at the driver, see ident.go. Test infrastructure only.

-- name: CreateDatabase :exec
CREATE DATABASE lk_ph_name;

-- name: CreateDatabaseFromTemplate :exec
CREATE DATABASE lk_ph_name TEMPLATE lk_ph_base;

-- name: SetPlannerRandomPageCost :exec
ALTER DATABASE lk_ph_name SET random_page_cost = 1.1;

-- name: SetPlannerEffectiveCacheSize :exec
ALTER DATABASE lk_ph_name SET effective_cache_size = '1GB';

-- name: DropDatabaseForce :exec
DROP DATABASE IF EXISTS lk_ph_name WITH (FORCE);

-- name: DropRole :exec
DROP ROLE IF EXISTS lk_ph_name;

-- name: CreateAppRole :exec
CREATE ROLE lk_ph_name LOGIN PASSWORD 'lk_ph_password' NOSUPERUSER NOINHERIT NOCREATEROLE NOCREATEDB;

-- name: MarkDatabaseTemplate :exec
ALTER DATABASE lk_ph_name WITH IS_TEMPLATE true ALLOW_CONNECTIONS false;

-- name: RetireTemplate :exec
ALTER DATABASE lk_ph_name WITH IS_TEMPLATE false;

-- name: RenameDatabase :exec
-- sqlc drops a bare RENAME and COMMENT as schema DDL, so they run in a DO block, which it keeps as a query.
DO $$ BEGIN ALTER DATABASE lk_ph_name RENAME TO lk_ph_base; END $$;

-- name: CommentOnDatabase :exec
DO $$ BEGIN COMMENT ON DATABASE lk_ph_name IS 'lk_ph_comment'; END $$;

-- name: VacuumSharedCatalogs :exec
VACUUM pg_catalog.pg_database, pg_catalog.pg_shdepend, pg_catalog.pg_shdescription;

-- name: ListDatabaseNames :many
SELECT datname::text FROM pg_database WHERE starts_with(datname, @prefix::text);

-- name: ListTemplateDatabases :many
SELECT datname::text AS name, COALESCE(shobj_description(oid, 'pg_database'), '')::text AS comment
FROM   pg_database WHERE starts_with(datname, @prefix::text);

-- name: ListRoleNames :many
SELECT rolname::text FROM pg_roles WHERE starts_with(rolname, @prefix::text);

-- name: LockSession :exec
SELECT pg_advisory_lock(@class::int, hashtext(@key::text));

-- name: TryLockSession :one
SELECT pg_try_advisory_lock(@class::int, hashtext(@key::text))::boolean;

-- name: UnlockSession :exec
SELECT pg_advisory_unlock(@class::int, hashtext(@key::text));

-- name: LockBuild :exec
SELECT pg_advisory_lock(@class::int, 0);

-- name: UnlockBuild :exec
SELECT pg_advisory_unlock(@class::int, 0);

-- name: LockSharedSession :exec
SELECT pg_advisory_lock_shared(@class::int, hashtext(@key::text));

-- name: UnlockAllSession :exec
SELECT pg_advisory_unlock_all();

-- name: RollbackTransaction :exec
ROLLBACK;

-- name: ResetSessionSettings :exec
RESET ALL;
