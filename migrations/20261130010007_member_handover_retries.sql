-- Leavers (ADR 0077), review fix wave: a hand-over never stays "running" for ever (LVR-I4), and every
-- hand-over names exactly one actor (LVR-M6).
--
-- A hand-over whose module never reports (a dead-lettered event, a handler that cannot run) reads
-- needs_attention once it is older than its bound: the Team list flags it as work waiting, and the
-- admin may retry it. The retry re-sends the stored plan to the kinds that never reported, so the plan
-- the deactivation decided is kept on the row (plan: the wire plan, written once). Each retry is a row
-- of member_handover_retries (who retried and when: the bound restarts from the latest), written once.
--
-- member_handovers names the admin or, for platform staff, the operator: exactly one, as the three
-- assignment histories already do (ck_*_one_actor). Additive; nothing is backfilled (pre-launch).

-- +goose Up
-- +goose StatementBegin

ALTER TABLE identity.member_handovers
    ADD COLUMN plan jsonb NOT NULL DEFAULT '{}'::jsonb,
    ADD CONSTRAINT ck_member_handovers_one_actor
        CHECK ((created_by_membership_id IS NULL) <> (act_operator_id IS NULL));

CREATE TABLE identity.member_handover_retries (
    id                       uuid        PRIMARY KEY,
    handover_id              uuid        NOT NULL,
    tenant_id                uuid        NOT NULL,
    created_by_membership_id uuid        NULL,
    act_operator_id          uuid        NULL REFERENCES identity.persons (id),
    created_at               timestamptz NOT NULL,
    CONSTRAINT ck_member_handover_retries_one_actor
        CHECK ((created_by_membership_id IS NULL) <> (act_operator_id IS NULL)),
    CONSTRAINT fk_member_handover_retries_handover
        FOREIGN KEY (handover_id, tenant_id) REFERENCES identity.member_handovers (id, tenant_id),
    CONSTRAINT fk_member_handover_retries_created_by
        FOREIGN KEY (created_by_membership_id, tenant_id) REFERENCES identity.tenant_memberships (id, tenant_id)
);

-- A handover's latest retry (the status bound restarts from it).
CREATE INDEX idx_member_handover_retries_handover
    ON identity.member_handover_retries (tenant_id, handover_id, created_at DESC);

ALTER TABLE identity.member_handover_retries ENABLE ROW LEVEL SECURITY;
ALTER TABLE identity.member_handover_retries FORCE  ROW LEVEL SECURITY;

CREATE POLICY member_handover_retries_select ON identity.member_handover_retries
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY member_handover_retries_insert ON identity.member_handover_retries
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

COMMENT ON TABLE identity.member_handover_retries IS
    'ADR 0077. A retry of a hand-over that needed attention: who asked and when. Written once.';
COMMENT ON COLUMN identity.member_handovers.plan IS
    'ADR 0077. The plan the deactivation decided, as the event carried it: a retry re-sends it.';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP TABLE IF EXISTS identity.member_handover_retries;
ALTER TABLE identity.member_handovers
    DROP CONSTRAINT IF EXISTS ck_member_handovers_one_actor,
    DROP COLUMN IF EXISTS plan;

-- +goose StatementEnd
