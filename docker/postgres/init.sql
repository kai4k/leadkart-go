-- =========================================================================
-- LeadKart Go — PostgreSQL initialization (docker-entrypoint-initdb.d).
-- =========================================================================
-- Runs ONCE when the data volume is empty, AS the postgres superuser the
-- entrypoint creates. Both compose.yml (dev) and compose.prod.yml mount
-- this file into /docker-entrypoint-initdb.d/.
--
-- Scope (deliberately minimal — `database.md` "Single schema writer"
-- says MigrationRunner owns ALL schema):
--   1. Enable pg_stat_statements extension (compose `command:` preloads
--      the .so but the EXTENSION must be installed once).
--   2. Create the leadkart_app + leadkart_test runtime roles, EMPTY of
--      privileges. They MUST exist when the migrate container runs: migration
--      20260606000001_application_role_grants.sql grants leadkart_app its
--      privileges (and is a no-op if the role is missing).
--
-- Out of scope (NEVER add here — owned by migrations):
--   - CREATE SCHEMA (migrations 20260505000001 + 20260505000002 + ...)
--   - app.current_tenant() / app.is_platform() (migration 20260505000001)
--   - GRANT / ALTER DEFAULT PRIVILEGES for leadkart_app: they live in
--     migrations, starting with 20260606000001 (USAGE on every application
--     schema; SELECT/INSERT/UPDATE/DELETE on tables; USAGE/SELECT on sequences;
--     EXECUTE on app.* functions; default privileges so tables created later
--     in those schemas by the migration owner are covered). A NEW schema is NOT
--     covered automatically: its init migration must carry its own
--     GRANT USAGE ON SCHEMA + ALTER DEFAULT PRIVILEGES for leadkart_app, and
--     TestAppRoleHasPrivilegesOnEveryApplicationTable fails CI if it does not.
--     leadkart_test is not granted anything by migrations (dev/test-runner role).
--
-- Passwords:
--   The literals below are dev values. Where the container has
--   POSTGRES_APP_PASSWORD set (compose.prod.yml), leadkart_app gets that
--   password instead, so the api and worker can connect on first boot.
--   leadkart_test keeps its literal: change it by hand in production.
-- =========================================================================

-- Extension prerequisites
CREATE EXTENSION IF NOT EXISTS pg_stat_statements;
CREATE EXTENSION IF NOT EXISTS pgcrypto;

-- Runtime roles per multi-tenancy.md "Three Postgres roles"
DO $$
BEGIN
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        CREATE ROLE leadkart_app
            WITH LOGIN
                 NOSUPERUSER NOINHERIT NOCREATEROLE NOCREATEDB
                 PASSWORD 'leadkart_app_dev_local_rotate_in_prod';
    END IF;

    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'leadkart_test') THEN
        CREATE ROLE leadkart_test
            WITH LOGIN
                 NOSUPERUSER NOINHERIT NOCREATEROLE NOCREATEDB
                 PASSWORD 'leadkart_test_dev_placeholder_rotate_in_prod';
    END IF;
END
$$;

\getenv app_password POSTGRES_APP_PASSWORD
\if :{?app_password}
ALTER ROLE leadkart_app WITH PASSWORD :'app_password';
-- Tests never run here, and the role's committed password must not log in.
ALTER ROLE leadkart_test NOLOGIN;
\endif
