-- LeadKart Go — the exports module: files a job builds for one member (ADR 0094). A row is a work
-- item, not a business record: the daily job deletes rows older than seven days.

-- +goose Up
-- +goose StatementBegin
CREATE SCHEMA exports;

CREATE TABLE exports.requests (
    tenant_id     UUID        NOT NULL,
    id            UUID        NOT NULL,
    membership_id UUID        NOT NULL,
    route         TEXT        NOT NULL,
    name          TEXT        NOT NULL,
    format        TEXT        NOT NULL,
    query         TEXT        NOT NULL,
    claims        JSONB       NOT NULL,
    status        TEXT        NOT NULL,
    row_count     INT         NOT NULL DEFAULT 0,
    file_name     TEXT        NOT NULL DEFAULT '',
    object_key    TEXT        NOT NULL DEFAULT '',
    created_at    TIMESTAMPTZ NOT NULL,
    ready_at      TIMESTAMPTZ,
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT exports_requests_format_check CHECK (format IN ('csv','xlsx','json')),
    CONSTRAINT exports_requests_status_check CHECK (status IN ('pending','ready','failed')),
    CONSTRAINT exports_requests_ready_check CHECK ((status = 'ready') = (ready_at IS NOT NULL)),
    CONSTRAINT exports_requests_rows_check CHECK (row_count >= 0)
);
CREATE INDEX idx_exports_requests_pending ON exports.requests (tenant_id, membership_id) WHERE status = 'pending';

COMMENT ON TABLE exports.requests IS 'no-author: membership_id names the member who asked; only the export job changes a row';

ALTER TABLE exports.requests ENABLE ROW LEVEL SECURITY;
ALTER TABLE exports.requests FORCE ROW LEVEL SECURITY;
CREATE POLICY exports_requests_select ON exports.requests FOR SELECT
    USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY exports_requests_insert ON exports.requests FOR INSERT
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY exports_requests_update ON exports.requests FOR UPDATE
    USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY exports_requests_delete ON exports.requests FOR DELETE
    USING (tenant_id = app.current_tenant() OR app.is_platform());
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE IF EXISTS exports.requests;
DROP SCHEMA IF EXISTS exports;
-- +goose StatementEnd
