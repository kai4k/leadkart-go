-- ADR 0076 L12: the reporting-line history.
--
-- Every manager change (set, replace, clear, a member added with a manager, one report moved by the
-- bulk transfer) appends ONE row here, in the same transaction as the change: who the member reported
-- to before and after, who changed it, why, and when. It is the people-side twin of
-- crm.assignment_history. A row is never edited and never deleted (owner rule: no deletes; ADR 0071:
-- history is kept without an age limit), so the table grants the application role SELECT and INSERT
-- only (pg.TablePrivilegeExceptions pins it), and carries no UPDATE or DELETE policy.
--
-- changed_by_membership_id is the member of THIS company who made the change; it is NULL when
-- platform staff made it (an operator under the operator scope, an impersonation session), and
-- act_operator_id then holds the operator's person for the platform's own trail. The company-facing
-- read shows "support" and never the operator.
--
-- Additive only. Nothing is backfilled (pre-launch): a member's history starts at their next change.
--
-- The migration number is deliberately not the next consecutive one: parallel branches of the same
-- phase add their own migrations, and a shared number would collide when they merge.

-- +goose Up
-- +goose StatementBegin

CREATE TABLE identity.reporting_line_history (
    id                        uuid        PRIMARY KEY,
    tenant_id                 uuid        NOT NULL,
    membership_id             uuid        NOT NULL,
    previous_manager_id       uuid        NULL,
    manager_id                uuid        NULL,
    changed_by_membership_id  uuid        NULL,
    act_operator_id           uuid        NULL REFERENCES identity.persons (id),
    reason                    text        NOT NULL DEFAULT '' CHECK (length(reason) <= 500),
    batch_id                  uuid        NULL,
    changed_at                timestamptz NOT NULL,
    -- the same-company guarantee of every reporting link: a row can never name a member of another company
    CONSTRAINT fk_reporting_history_member
        FOREIGN KEY (membership_id, tenant_id) REFERENCES identity.tenant_memberships (id, tenant_id),
    CONSTRAINT fk_reporting_history_previous
        FOREIGN KEY (previous_manager_id, tenant_id) REFERENCES identity.tenant_memberships (id, tenant_id),
    CONSTRAINT fk_reporting_history_manager
        FOREIGN KEY (manager_id, tenant_id) REFERENCES identity.tenant_memberships (id, tenant_id),
    CONSTRAINT fk_reporting_history_changed_by
        FOREIGN KEY (changed_by_membership_id, tenant_id) REFERENCES identity.tenant_memberships (id, tenant_id)
);

-- A member's history, newest first (the keyset of GET /users/{id}/reporting-history).
CREATE INDEX idx_reporting_history_member
    ON identity.reporting_line_history (tenant_id, membership_id, changed_at DESC, id DESC);

ALTER TABLE identity.reporting_line_history ENABLE ROW LEVEL SECURITY;
ALTER TABLE identity.reporting_line_history FORCE  ROW LEVEL SECURITY;

CREATE POLICY reporting_line_history_select ON identity.reporting_line_history
    FOR SELECT
    USING (tenant_id = app.current_tenant() OR app.is_platform());

CREATE POLICY reporting_line_history_insert ON identity.reporting_line_history
    FOR INSERT
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

-- Append-only: no UPDATE or DELETE policy, and no UPDATE or DELETE privilege for the application role.
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        REVOKE UPDATE, DELETE ON identity.reporting_line_history FROM leadkart_app;
    END IF;
END
$$;

COMMENT ON TABLE identity.reporting_line_history IS
    'ADR 0076 L12. Append-only: one row per manager change of a member (previous and new manager, who, why, when). Never updated, never deleted.';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP TABLE IF EXISTS identity.reporting_line_history;

-- +goose StatementEnd
