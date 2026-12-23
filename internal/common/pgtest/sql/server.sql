-- What the harness tests read from the servers they start: migrations, grants, databases, roles.

-- name: GooseMigrationsApplied :one
SELECT count(*)::int AS applied FROM goose_db_version WHERE version_id > 0 HAVING count(*) > 100;

-- name: AppRoleHasPersonsGrants :one
SELECT has_table_privilege('identity.persons', 'SELECT, INSERT, UPDATE, DELETE')::boolean AS granted;

-- name: CurrentUserAtDatabase :one
SELECT (current_user || '@' || current_database())::text AS who;

-- name: OnlyHereExists :one
SELECT (to_regclass('public.only_here') IS NOT NULL)::boolean AS present;

-- name: MoreExists :one
SELECT (to_regclass('public.more') IS NOT NULL)::boolean AS present;

-- name: IdentitySchemaExists :one
SELECT (to_regnamespace('identity') IS NOT NULL)::boolean AS present;

-- name: DatabaseExists :one
SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = sqlc.arg(name)::text)::boolean AS present;

-- name: AppRoleExists :one
SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app')::boolean AS present;

-- name: CurrentUserIsAppRole :one
SELECT (current_user = 'leadkart_app')::boolean AS is_app;

-- name: BuiltAt :one
SELECT at::text AS built_at FROM public.built;

-- name: CountTemplateDatabases :one
SELECT count(*)::int AS templates FROM pg_database WHERE datname LIKE 'lk\_tmpl\_%';
