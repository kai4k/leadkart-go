-- ADR 0076 H8: the database is the second line of defence for the reporting tree.
--
-- The identity command (PUT /users/{id}/manager) already refuses a cycle and a tree deeper than
-- hierarchy.MaxReportingDepth (64) under the tenant authority lock. This trigger refuses the same two
-- things for any write that bypasses the command: a seed, an import, repair SQL. Before it, the table
-- refused only a member reporting to itself.
--
-- The check walks at most 64 ancestors of the NEW manager. It raises when it meets the row's own id (a
-- cycle) or when the manager has more than 64 ancestors (the new member would sit deeper than level
-- 64). It does not measure the height of the subtree under the row (the command does); the read walk
-- is capped at the same depth, so a deep tree can never make a request loop.
--
-- Additive only. No row is touched. The constant 64 is hierarchy.MaxReportingDepth in Go; change both
-- together.

-- +goose Up
-- +goose StatementBegin

CREATE FUNCTION identity.guard_reporting_line() RETURNS trigger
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

CREATE TRIGGER trg_memberships_reports_to_guard
    BEFORE INSERT OR UPDATE OF reports_to ON identity.tenant_memberships
    FOR EACH ROW
    WHEN (NEW.reports_to IS NOT NULL)
    EXECUTE FUNCTION identity.guard_reporting_line();

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP TRIGGER IF EXISTS trg_memberships_reports_to_guard ON identity.tenant_memberships;
DROP FUNCTION IF EXISTS identity.guard_reporting_line();

-- +goose StatementEnd
