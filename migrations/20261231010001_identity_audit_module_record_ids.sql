-- The company's activity feed filters by module and by record (W3 lists, L28). Both are derived from what
-- the row already holds, so they are generated columns: no writer changes and no row can disagree.
--   module:     the path segment of an edge write row's route ('PATCH /api/v1/crm/...' is crm), else the
--               prefix of an event row's action ('crm.lead.assigned.v1' is crm); NULL for a write that no
--               route answered. audit.Modules is the same vocabulary.
--   record_id, sub_record_id: the first and second UUID of the request path (payload path_ids, in the order the
--               route names them), without the company's own. No route names more than two. Two columns, not an
--               array: a record's history walks a btree per id and merges, which no GIN index can do in order.
-- The time indexes take id, the feed's tiebreak, so a budgeted walk seeks them key by key.

-- +goose Up
-- +goose StatementBegin
CREATE FUNCTION common.audit_module(action text, payload jsonb) RETURNS text
    LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
    SELECT CASE
        WHEN action IN ('api.write', 'platform.scope.write', 'platform.scope.read') THEN
            CASE split_part(split_part(payload ->> 'route', '/api/v1/', 2), '/', 1)
                WHEN 'company' THEN 'companysettings'
                WHEN 'auth' THEN 'identity'
                WHEN 'users' THEN 'identity'
                WHEN 'roles' THEN 'identity'
                WHEN 'tenants' THEN 'identity'
                WHEN 'permissions' THEN 'identity'
                WHEN 'permission-requests' THEN 'identity'
                WHEN 'email-change-requests' THEN 'identity'
                WHEN 'sessions' THEN 'identity'
                WHEN 'persons' THEN 'identity'
                WHEN 'saved-views' THEN 'identity'
                WHEN 'saved-view-defaults' THEN 'identity'
                WHEN 'crm' THEN 'crm'
                WHEN 'leads' THEN 'crm'
                WHEN 'orders' THEN 'orders'
                WHEN 'sales-targets' THEN 'orders'
                WHEN 'dispatch' THEN 'dispatch'
                WHEN 'documents' THEN 'documents'
                WHEN 'files' THEN 'documents'
                WHEN 'inventory' THEN 'inventory'
                WHEN 'purchase' THEN 'purchase'
                WHEN 'tasks' THEN 'tasks'
                WHEN 'notifications' THEN 'notifications'
                WHEN 'imports' THEN 'imports'
                WHEN 'platform' THEN 'platform'
                WHEN 'marketplace' THEN 'platform'
            END
        WHEN split_part(action, '.', 1) IN ('mfa_keys', 'mfa_reset', 'bootstrap') THEN 'identity'
        ELSE split_part(action, '.', 1)
    END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION common.audit_record_id(payload jsonb, n int) RETURNS uuid
    LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
    SELECT (array_agg(payload -> 'path_ids' ->> r.m[1] ORDER BY r.ord)
            FILTER (WHERE r.m[1] <> 'tenantId'
                      AND payload -> 'path_ids' ->> r.m[1] ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'))[n]::uuid
    FROM regexp_matches(coalesce(payload ->> 'route', ''), '\{([A-Za-z0-9_]+)\}', 'g') WITH ORDINALITY AS r(m, ord)
$$;
-- +goose StatementEnd

-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE common.audit_log_entry
    ADD COLUMN module text GENERATED ALWAYS AS (common.audit_module(action, payload)) STORED,
    ADD COLUMN record_id uuid GENERATED ALWAYS AS (common.audit_record_id(payload, 1)) STORED,
    ADD COLUMN sub_record_id uuid GENERATED ALWAYS AS (common.audit_record_id(payload, 2)) STORED;

DROP INDEX common.idx_audit_tenant_time;
CREATE INDEX idx_audit_tenant_time
    ON common.audit_log_entry (tenant_id, occurred_at_utc DESC, id DESC)
    WHERE tenant_id IS NOT NULL;

DROP INDEX common.idx_audit_tenant_user_time;
-- The person is indexed as an expression so that idx_audit_user_time (a person across companies) cannot serve
-- the company's actor walk: the planner took it, dropped other companies' rows by filter and sorted for the tiebreak.
CREATE INDEX idx_audit_tenant_user_time
    ON common.audit_log_entry (tenant_id, (coalesce(user_id, '00000000-0000-0000-0000-000000000000'::uuid)), occurred_at_utc DESC, id DESC)
    WHERE tenant_id IS NOT NULL;

CREATE INDEX idx_audit_tenant_module_time
    ON common.audit_log_entry (tenant_id, module, occurred_at_utc DESC, id DESC)
    WHERE tenant_id IS NOT NULL;

-- The company's own trail never shows the platform-access rows, so a record's walk does not hold them.
CREATE INDEX idx_audit_tenant_record_time
    ON common.audit_log_entry (tenant_id, record_id, occurred_at_utc DESC, id DESC)
    WHERE record_id IS NOT NULL AND action NOT IN ('platform.scope.read', 'platform.scope.write');

CREATE INDEX idx_audit_tenant_sub_record_time
    ON common.audit_log_entry (tenant_id, sub_record_id, occurred_at_utc DESC, id DESC)
    WHERE sub_record_id IS NOT NULL AND action NOT IN ('platform.scope.read', 'platform.scope.write');
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP INDEX IF EXISTS common.idx_audit_tenant_sub_record_time;
DROP INDEX IF EXISTS common.idx_audit_tenant_record_time;
DROP INDEX IF EXISTS common.idx_audit_tenant_module_time;
DROP INDEX IF EXISTS common.idx_audit_tenant_user_time;
CREATE INDEX idx_audit_tenant_user_time
    ON common.audit_log_entry (tenant_id, user_id, occurred_at_utc DESC)
    WHERE tenant_id IS NOT NULL AND user_id IS NOT NULL;
DROP INDEX IF EXISTS common.idx_audit_tenant_time;
CREATE INDEX idx_audit_tenant_time
    ON common.audit_log_entry (tenant_id, occurred_at_utc DESC)
    WHERE tenant_id IS NOT NULL;
ALTER TABLE common.audit_log_entry
    DROP COLUMN IF EXISTS module,
    DROP COLUMN IF EXISTS record_id,
    DROP COLUMN IF EXISTS sub_record_id;
DROP FUNCTION IF EXISTS common.audit_module(text, jsonb);
DROP FUNCTION IF EXISTS common.audit_record_id(jsonb, int);
-- +goose StatementEnd
