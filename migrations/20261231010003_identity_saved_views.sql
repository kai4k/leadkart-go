-- W3 lists 5, Task E3: saved list views. A member saves the filters, sort, layout and columns of one
-- list under a name, private or shared with their reporting subtree. A view is archived, never deleted
-- (ADR 0071): neither table has a DELETE policy. One default per member per list is the defaults table's
-- primary key.
--
-- created_by_membership_id is the owner. payload holds URL filters and member ids only; the domain
-- refuses anything else (internal/identity/domain/savedview).
--
-- Additive. Nothing is rewritten; pre-launch, nothing to backfill.

-- +goose Up
-- +goose StatementBegin

CREATE TABLE identity.saved_views (
    id                       uuid        PRIMARY KEY,
    tenant_id                uuid        NOT NULL,
    created_by_membership_id uuid        NOT NULL,
    list_key                 text        NOT NULL CHECK (char_length(list_key) BETWEEN 1 AND 100),
    name                     text        NOT NULL CHECK (char_length(name) BETWEEN 1 AND 60),
    visibility               text        NOT NULL CHECK (visibility IN ('private', 'team')),
    payload                  jsonb       NOT NULL,
    archived_at              timestamptz NULL,
    created_at               timestamptz NOT NULL,
    updated_at               timestamptz NOT NULL,
    UNIQUE (tenant_id, id)
);

-- One member's live views of one list (the list read, the cap), one name each whatever the case.
CREATE UNIQUE INDEX uq_identity_saved_views_tenant_owner_list_name
    ON identity.saved_views (tenant_id, created_by_membership_id, list_key, lower(name))
    WHERE archived_at IS NULL;

ALTER TABLE identity.saved_views ENABLE ROW LEVEL SECURITY;
ALTER TABLE identity.saved_views FORCE  ROW LEVEL SECURITY;

CREATE POLICY saved_views_select ON identity.saved_views
    FOR SELECT
    USING (tenant_id = app.current_tenant() OR app.is_platform());

CREATE POLICY saved_views_insert ON identity.saved_views
    FOR INSERT
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

CREATE POLICY saved_views_update ON identity.saved_views
    FOR UPDATE
    USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

COMMENT ON TABLE identity.saved_views IS
    'SavedView aggregate (W3 lists 5). Archived, never deleted. Tenant-scoped FORCE RLS.';

CREATE TABLE identity.saved_view_defaults (
    tenant_id                uuid        NOT NULL,
    created_by_membership_id uuid        NOT NULL,
    list_key                 text        NOT NULL CHECK (char_length(list_key) BETWEEN 1 AND 100),
    view_id                  uuid        NULL,
    updated_at               timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, created_by_membership_id, list_key),
    FOREIGN KEY (tenant_id, view_id) REFERENCES identity.saved_views (tenant_id, id) ON DELETE RESTRICT
);

ALTER TABLE identity.saved_view_defaults ENABLE ROW LEVEL SECURITY;
ALTER TABLE identity.saved_view_defaults FORCE  ROW LEVEL SECURITY;

CREATE POLICY saved_view_defaults_select ON identity.saved_view_defaults
    FOR SELECT
    USING (tenant_id = app.current_tenant() OR app.is_platform());

CREATE POLICY saved_view_defaults_insert ON identity.saved_view_defaults
    FOR INSERT
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

CREATE POLICY saved_view_defaults_update ON identity.saved_view_defaults
    FOR UPDATE
    USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

COMMENT ON TABLE identity.saved_view_defaults IS
    'Which saved view a member opens a list with. view_id NULL: cleared. Tenant-scoped FORCE RLS.';

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

DROP TABLE IF EXISTS identity.saved_view_defaults;
DROP TABLE IF EXISTS identity.saved_views;

-- +goose StatementEnd
