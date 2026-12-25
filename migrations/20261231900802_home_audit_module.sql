-- The activity feed's module for /api/v1/home/... writes: a member's own preference, like saved views.
--
-- +goose Up
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION common.audit_module(action text, payload jsonb) RETURNS text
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
                WHEN 'home' THEN 'identity'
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
                WHEN 'people' THEN 'people'
                WHEN 'analytics' THEN 'analytics'
                WHEN 'platform' THEN 'platform'
                WHEN 'marketplace' THEN 'platform'
            END
        WHEN split_part(action, '.', 1) IN ('mfa_keys', 'mfa_reset', 'bootstrap') THEN 'identity'
        ELSE split_part(action, '.', 1)
    END
$$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION common.audit_module(action text, payload jsonb) RETURNS text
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
                WHEN 'people' THEN 'people'
                WHEN 'analytics' THEN 'analytics'
                WHEN 'platform' THEN 'platform'
                WHEN 'marketplace' THEN 'platform'
            END
        WHEN split_part(action, '.', 1) IN ('mfa_keys', 'mfa_reset', 'bootstrap') THEN 'identity'
        ELSE split_part(action, '.', 1)
    END
$$;
-- +goose StatementEnd

