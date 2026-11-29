-- Leavers (ADR 0077): what happens to a person's work when they are deactivated.
--
-- member_handovers is the plan one deactivation carried: who left, who decided, where the work was to
-- go (the team lead, a named member, or the lightest-loaded teammate), and what the deactivation
-- itself settled in its own transaction (reports moved or skipped, permission requests cancelled).
-- member_handover_results is what each module then did from the outbox, one row per kind of work
-- (leads, tasks): who received it, how the target was chosen, how many records moved and how many
-- stayed. Both are written once and never edited (a result is inserted by the one subscriber of its
-- kind; a redelivery is dropped by the primary key).
--
-- Additive only. Nothing is backfilled (pre-launch).

-- +goose Up
-- +goose StatementBegin

CREATE TABLE identity.member_handovers (
    id                         uuid        PRIMARY KEY,
    tenant_id                  uuid        NOT NULL,
    membership_id              uuid        NOT NULL,
    created_by_membership_id   uuid        NULL,
    reason                     text        NOT NULL CHECK (length(reason) <= 500),
    work_to                    text        NOT NULL CHECK (work_to IN ('manager', 'member', 'auto')),
    work_target_membership_id  uuid        NULL,
    reports_to_membership_id   uuid        NULL,
    reports_moved              integer     NOT NULL DEFAULT 0 CHECK (reports_moved >= 0),
    reports_skipped            integer     NOT NULL DEFAULT 0 CHECK (reports_skipped >= 0),
    requests_cancelled         integer     NOT NULL DEFAULT 0 CHECK (requests_cancelled >= 0),
    created_at                 timestamptz NOT NULL,
    CONSTRAINT uq_member_handovers_tenant UNIQUE (id, tenant_id),
    CONSTRAINT fk_member_handovers_member
        FOREIGN KEY (membership_id, tenant_id) REFERENCES identity.tenant_memberships (id, tenant_id),
    CONSTRAINT fk_member_handovers_requested_by
        FOREIGN KEY (created_by_membership_id, tenant_id) REFERENCES identity.tenant_memberships (id, tenant_id),
    CONSTRAINT fk_member_handovers_target
        FOREIGN KEY (work_target_membership_id, tenant_id) REFERENCES identity.tenant_memberships (id, tenant_id),
    CONSTRAINT fk_member_handovers_reports_to
        FOREIGN KEY (reports_to_membership_id, tenant_id) REFERENCES identity.tenant_memberships (id, tenant_id)
);

-- A member's handovers, newest first (the leaver's detail page reads the latest one).
CREATE INDEX idx_member_handovers_member
    ON identity.member_handovers (tenant_id, membership_id, created_at DESC, id DESC);

CREATE TABLE identity.member_handover_results (
    handover_id          uuid        NOT NULL,
    tenant_id            uuid        NOT NULL,
    kind                 text        NOT NULL CHECK (kind IN ('leads', 'tasks')),
    target_membership_id uuid        NULL,
    chosen               text        NOT NULL CHECK (chosen IN ('manager', 'member', 'auto', 'fallback')),
    assigned             integer     NOT NULL CHECK (assigned >= 0),
    remaining            integer     NOT NULL CHECK (remaining >= 0),
    -- the admin whose deactivation this answers (copied from the handover; NULL when platform staff made it)
    created_by_membership_id uuid    NULL,
    created_at           timestamptz NOT NULL,
    PRIMARY KEY (handover_id, kind),
    CONSTRAINT fk_member_handover_results_created_by
        FOREIGN KEY (created_by_membership_id, tenant_id) REFERENCES identity.tenant_memberships (id, tenant_id),
    CONSTRAINT fk_member_handover_results_handover
        FOREIGN KEY (handover_id, tenant_id) REFERENCES identity.member_handovers (id, tenant_id),
    CONSTRAINT fk_member_handover_results_target
        FOREIGN KEY (target_membership_id, tenant_id) REFERENCES identity.tenant_memberships (id, tenant_id)
);

ALTER TABLE identity.member_handovers ENABLE ROW LEVEL SECURITY;
ALTER TABLE identity.member_handovers FORCE  ROW LEVEL SECURITY;
ALTER TABLE identity.member_handover_results ENABLE ROW LEVEL SECURITY;
ALTER TABLE identity.member_handover_results FORCE  ROW LEVEL SECURITY;

CREATE POLICY member_handovers_select ON identity.member_handovers
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY member_handovers_insert ON identity.member_handovers
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY member_handover_results_select ON identity.member_handover_results
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY member_handover_results_insert ON identity.member_handover_results
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

COMMENT ON TABLE identity.member_handovers IS
    'ADR 0077. The plan one deactivation carried and what its own transaction settled. Written once.';
COMMENT ON TABLE identity.member_handover_results IS
    'ADR 0077. What each module did with a handover: one row per kind of work. Written once.';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP TABLE IF EXISTS identity.member_handover_results;
DROP TABLE IF EXISTS identity.member_handovers;

-- +goose StatementEnd
