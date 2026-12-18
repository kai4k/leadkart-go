-- A supply contact, a verification call and a lead tier are business records, never deleted (ADR 0071; the marketplace owner rule: active
-- and inactive only). The platform schema's default privileges hand the application role DELETE on every new table, so this takes it
-- away. pg.TablePrivilegeExceptions pins the three tables to SELECT, INSERT and UPDATE; the boot check refuses a role that holds more.
-- Nothing deletes from them (a contact is marked, a lead unlisted). A verification call is an append-only log (platform_init, the
-- append-only mark on its repository): nothing updates it either, so UPDATE goes too.
--
-- A migration of its own, apart from the ones that create the tables, so the repair that re-runs the base grants
-- (docs/deploy/production-checklist.md, "The application role") can run this Up block after them.
--
-- IDEMPOTENT; a NO-OP where the role does not exist.

-- +goose Up
-- +goose StatementBegin

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        REVOKE DELETE ON platform.unverified_contacts, platform.verification_calls, platform.lead_tiers FROM leadkart_app;
        REVOKE UPDATE ON platform.verification_calls FROM leadkart_app;
    END IF;
END
$$;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        GRANT DELETE ON platform.unverified_contacts, platform.verification_calls, platform.lead_tiers TO leadkart_app;
        GRANT UPDATE ON platform.verification_calls TO leadkart_app;
    END IF;
END
$$;

-- +goose StatementEnd
