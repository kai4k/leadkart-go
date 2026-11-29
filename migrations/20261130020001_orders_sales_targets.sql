-- Sales targets (backlog pass 2026-11-29, design sales-targets-design.md).
--
-- One target plan per member per month: a money value (nullable) plus up to 200 product
-- lines (boxes). A team's target is the sum of its subtree, computed by the reads; nothing
-- here stores a team number. Plans are never deleted: clearing sets value_paise to NULL and
-- the history keeps every version (owner rule: nothing is deleted).
--
-- The history table is append-only (ADR 0070 D4 shape): the application role gets SELECT
-- and INSERT only (pg.TablePrivilegeExceptions pins it).
--
-- membership_id and the *_membership_id columns name members of the identity module, so
-- they stay bare uuids (ADR 0001: no cross-schema foreign keys).

-- +goose Up
-- +goose StatementBegin

CREATE TABLE orders.target_plans (
    tenant_id     uuid        NOT NULL,
    id            uuid        NOT NULL,
    membership_id uuid        NOT NULL,
    -- the month, YYYY-MM, in the company's business calendar
    period        char(7)     NOT NULL CHECK (period ~ '^\d{4}-(0[1-9]|1[0-2])$'),
    value_paise   bigint      NULL CHECK (value_paise IS NULL OR value_paise >= 0),
    version       int         NOT NULL CHECK (version >= 1),
    -- NULL when platform staff made the last change (the history row names the operator's subject)
    updated_by    uuid        NULL,
    updated_at    timestamptz NOT NULL,
    -- who first set a target for this member-month; NULL when platform staff did
    created_by_membership_id uuid NULL,
    PRIMARY KEY (tenant_id, id),
    UNIQUE (tenant_id, membership_id, period)
);

-- The grid and the roll-up read one month (or a few) for a company.
CREATE INDEX idx_orders_target_plans_tenant_period
    ON orders.target_plans (tenant_id, period, membership_id);

CREATE TABLE orders.target_plan_lines (
    tenant_id  uuid   NOT NULL,
    plan_id    uuid   NOT NULL,
    product_id uuid   NOT NULL,
    quantity   bigint NOT NULL CHECK (quantity > 0),
    -- who set the line; NULL when platform staff did
    created_by_membership_id uuid NULL,
    PRIMARY KEY (tenant_id, plan_id, product_id),
    FOREIGN KEY (tenant_id, plan_id) REFERENCES orders.target_plans (tenant_id, id)
);

CREATE TABLE orders.target_plan_history (
    tenant_id                uuid        NOT NULL,
    id                       uuid        NOT NULL,
    plan_id                  uuid        NOT NULL,
    membership_id            uuid        NOT NULL,
    period                   char(7)     NOT NULL,
    version                  int         NOT NULL,
    value_paise              bigint      NULL,
    lines                    jsonb       NOT NULL DEFAULT '[]'::jsonb,
    -- NULL when platform staff made the change; act_sub then holds the operator's subject
    created_by_membership_id uuid        NULL,
    act_sub                  text        NOT NULL DEFAULT '' CHECK (length(act_sub) <= 200),
    reason                   text        NOT NULL DEFAULT '' CHECK (length(reason) <= 500),
    changed_at               timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, id)
);

-- A member-month's trail, newest first.
CREATE INDEX idx_orders_target_plan_history_member
    ON orders.target_plan_history (tenant_id, membership_id, period, version DESC);

ALTER TABLE orders.target_plans ENABLE ROW LEVEL SECURITY;
ALTER TABLE orders.target_plans FORCE  ROW LEVEL SECURITY;
CREATE POLICY orders_target_plans_select ON orders.target_plans
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY orders_target_plans_insert ON orders.target_plans
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY orders_target_plans_update ON orders.target_plans
    FOR UPDATE USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

ALTER TABLE orders.target_plan_lines ENABLE ROW LEVEL SECURITY;
ALTER TABLE orders.target_plan_lines FORCE  ROW LEVEL SECURITY;
CREATE POLICY orders_target_plan_lines_select ON orders.target_plan_lines
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY orders_target_plan_lines_insert ON orders.target_plan_lines
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY orders_target_plan_lines_update ON orders.target_plan_lines
    FOR UPDATE USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY orders_target_plan_lines_delete ON orders.target_plan_lines
    FOR DELETE USING (tenant_id = app.current_tenant() OR app.is_platform());

ALTER TABLE orders.target_plan_history ENABLE ROW LEVEL SECURITY;
ALTER TABLE orders.target_plan_history FORCE  ROW LEVEL SECURITY;
CREATE POLICY orders_target_plan_history_select ON orders.target_plan_history
    FOR SELECT USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY orders_target_plan_history_insert ON orders.target_plan_history
    FOR INSERT WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

-- Append-only: no UPDATE or DELETE policy, and no such privilege for the application role.
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        REVOKE UPDATE, DELETE ON orders.target_plan_history FROM leadkart_app;
    END IF;
END
$$;

COMMENT ON TABLE orders.target_plans IS
    'A member''s sales target for one month: a value in paise (NULL = cleared) and product lines. Never deleted; a team''s target is the sum of its subtree, computed by the reads.';
COMMENT ON TABLE orders.target_plan_history IS
    'Append-only: every version of every target plan (value, lines, who, why, when). Never updated, never deleted.';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP TABLE IF EXISTS orders.target_plan_history;
DROP TABLE IF EXISTS orders.target_plan_lines;
DROP TABLE IF EXISTS orders.target_plans;

-- +goose StatementEnd
