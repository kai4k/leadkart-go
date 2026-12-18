-- A second factor is revoked, a recovery code spent or replaced, a sign-in challenge spent and a person's MFA
-- budget spent, never deleted (ADR 0071, production
-- lane Task 13). The identity schema's default privileges hand the application role DELETE on
-- every new table, so this takes it away. pg.TablePrivilegeExceptions pins the four tables to SELECT, INSERT
-- and UPDATE; the boot check refuses a role that holds more.
--
-- A migration of its own, apart from the one that creates the table, so the repair that re-runs the base
-- grants (docs/deploy/production-checklist.md, "The application role") can run this Up block after them.
--
-- IDEMPOTENT; a NO-OP where the role does not exist.

-- +goose Up
-- +goose StatementBegin

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        REVOKE DELETE ON identity.mfa_factors, identity.mfa_recovery_codes, identity.mfa_challenges, identity.mfa_attempt_budgets FROM leadkart_app;
    END IF;
END
$$;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        GRANT DELETE ON identity.mfa_factors, identity.mfa_recovery_codes, identity.mfa_challenges, identity.mfa_attempt_budgets TO leadkart_app;
    END IF;
END
$$;

-- +goose StatementEnd
