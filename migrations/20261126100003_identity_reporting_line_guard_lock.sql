-- ADR 0076 H8 (review G4 M-4): the reporting-line trigger takes the tenant authority lock.
--
-- In READ COMMITTED each trigger run reads the COMMITTED tree, so two concurrent writes that bypass
-- the command (a seed, an import, repair SQL) could each pass the check and then close a cycle
-- together (a -> b in one session, b -> a in the other). The identity command is already serialised by
-- the authority lock (identity.authority:<tenant>, internal/identity/adapters/authority_lock_pg.go);
-- the trigger now takes the SAME transaction-scoped advisory lock, which is re-entrant for the command
-- that already holds it. The second writer waits for the first to commit, then walks a tree that
-- includes the first write and refuses the cycle.
--
-- The function body is otherwise the one from 20261126000004. Additive: CREATE OR REPLACE only.

-- +goose Up
-- +goose StatementBegin

CREATE OR REPLACE FUNCTION identity.guard_reporting_line() RETURNS trigger
LANGUAGE plpgsql
AS $$
DECLARE
    cur  uuid := NEW.reports_to;
    hops integer := 0;
BEGIN
    PERFORM pg_advisory_xact_lock(hashtextextended('identity.authority:' || NEW.tenant_id::text, 0));
    WHILE cur IS NOT NULL LOOP
        IF cur = NEW.id THEN
            RAISE EXCEPTION 'reporting line would form a cycle'
                USING ERRCODE = '23514', CONSTRAINT = 'membership_reports_to_no_cycle';
        END IF;
        hops := hops + 1;
        IF hops > 64 THEN
            RAISE EXCEPTION 'reporting line deeper than 64 levels'
                USING ERRCODE = '23514', CONSTRAINT = 'membership_reports_to_max_depth';
        END IF;
        SELECT m.reports_to INTO cur
        FROM   identity.tenant_memberships m
        WHERE  m.id = cur AND m.tenant_id = NEW.tenant_id;
    END LOOP;
    RETURN NEW;
END;
$$;

COMMENT ON FUNCTION identity.guard_reporting_line() IS
    'ADR 0076 H8: refuses a reports_to that closes a cycle or sits deeper than 64 levels (hierarchy.MaxReportingDepth), under the tenant authority advisory lock so concurrent bypassing writes are serialised.';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

CREATE OR REPLACE FUNCTION identity.guard_reporting_line() RETURNS trigger
LANGUAGE plpgsql
AS $$
DECLARE
    cur  uuid := NEW.reports_to;
    hops integer := 0;
BEGIN
    WHILE cur IS NOT NULL LOOP
        IF cur = NEW.id THEN
            RAISE EXCEPTION 'reporting line would form a cycle'
                USING ERRCODE = '23514', CONSTRAINT = 'membership_reports_to_no_cycle';
        END IF;
        hops := hops + 1;
        IF hops > 64 THEN
            RAISE EXCEPTION 'reporting line deeper than 64 levels'
                USING ERRCODE = '23514', CONSTRAINT = 'membership_reports_to_max_depth';
        END IF;
        SELECT m.reports_to INTO cur
        FROM   identity.tenant_memberships m
        WHERE  m.id = cur AND m.tenant_id = NEW.tenant_id;
    END LOOP;
    RETURN NEW;
END;
$$;

COMMENT ON FUNCTION identity.guard_reporting_line() IS
    'ADR 0076 H8: refuses a reports_to that closes a cycle or sits deeper than 64 levels (hierarchy.MaxReportingDepth).';

-- +goose StatementEnd
