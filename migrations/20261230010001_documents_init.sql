-- LeadKart Go — the documents module: uploaded letterhead images, the archive of rendered documents
-- and their share links (ADR 0091).
--
-- files       an uploaded image (letterhead logo, signature), re-encoded as PNG; its bytes are an
--             object of the store under object_key. Never rewritten or deleted.
-- renditions  one archived PDF of one version of one business document. The first rendition of a
--             (kind, source, version, variant, params) wins and is served ever after.
-- share_links an expiring public link to one rendition; only the SHA-256 of its token is kept.
--             Updated once, to revoke it; never deleted.

-- +goose Up
-- +goose StatementBegin
CREATE SCHEMA documents;

CREATE TABLE documents.files (
    tenant_id                      UUID        NOT NULL,
    id                             UUID        NOT NULL,
    purpose                        TEXT        NOT NULL,
    content_type                   TEXT        NOT NULL,
    size_bytes                     BIGINT      NOT NULL,
    width                          INT         NOT NULL,
    height                         INT         NOT NULL,
    sha256                         BYTEA       NOT NULL,
    object_key                     TEXT        NOT NULL,
    original_name                  TEXT        NOT NULL,
    created_by_membership_id      UUID,
    created_by_operator_person_id UUID,
    created_at                     TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT documents_files_purpose_check CHECK (purpose IN ('letterhead_logo','signature')),
    CONSTRAINT documents_files_content_type_check CHECK (content_type = 'image/png'),
    CONSTRAINT documents_files_size_check CHECK (size_bytes BETWEEN 1 AND 1048576),
    CONSTRAINT documents_files_dimensions_check CHECK (width BETWEEN 1 AND 4096 AND height BETWEEN 1 AND 4096),
    CONSTRAINT documents_files_sha256_check CHECK (octet_length(sha256) = 32),
    CONSTRAINT documents_files_original_name_check CHECK (char_length(original_name) <= 200),
    CONSTRAINT documents_files_uploader_check CHECK (num_nonnulls(created_by_membership_id, created_by_operator_person_id) = 1)
);

CREATE TABLE documents.renditions (
    tenant_id                      UUID        NOT NULL,
    id                             UUID        NOT NULL,
    kind                           TEXT        NOT NULL,
    source_id                      UUID        NOT NULL,
    source_version                 INT         NOT NULL,
    variant                        TEXT        NOT NULL,
    params_key                     TEXT        NOT NULL DEFAULT '',
    number                         TEXT        NOT NULL,
    template_version               INT         NOT NULL,
    object_key                     TEXT        NOT NULL,
    sha256                         BYTEA       NOT NULL,
    size_bytes                     BIGINT      NOT NULL,
    page_count                     INT         NOT NULL,
    trigger                        TEXT        NOT NULL,
    rendered_at                    TIMESTAMPTZ NOT NULL,
    created_by_membership_id      UUID,
    created_by_operator_person_id UUID,
    PRIMARY KEY (tenant_id, id),
    CONSTRAINT documents_renditions_source_version_check CHECK (source_version >= 0),
    CONSTRAINT documents_renditions_variant_check CHECK (variant IN ('print','share')),
    CONSTRAINT documents_renditions_params_key_check CHECK (char_length(params_key) <= 64),
    CONSTRAINT documents_renditions_number_check CHECK (char_length(number) <= 60),
    CONSTRAINT documents_renditions_template_version_check CHECK (template_version > 0),
    CONSTRAINT documents_renditions_sha256_check CHECK (octet_length(sha256) = 32),
    CONSTRAINT documents_renditions_size_check CHECK (size_bytes > 0 AND page_count > 0),
    CONSTRAINT documents_renditions_trigger_check CHECK (trigger IN ('issued','requested')),
    CONSTRAINT documents_renditions_renderer_check CHECK (num_nonnulls(created_by_membership_id, created_by_operator_person_id) <= 1)
);
CREATE UNIQUE INDEX uq_documents_renditions_key
    ON documents.renditions (tenant_id, kind, source_id, source_version, variant, params_key);

CREATE TABLE documents.share_links (
    tenant_id                     UUID        NOT NULL,
    id                            UUID        NOT NULL,
    rendition_id                  UUID        NOT NULL,
    variant                       TEXT        NOT NULL,
    kind                          TEXT        NOT NULL,
    source_id                     UUID        NOT NULL,
    token_sha256                  BYTEA       NOT NULL,
    expires_at                    TIMESTAMPTZ NOT NULL,
    created_at                    TIMESTAMPTZ NOT NULL,
    created_by_membership_id      UUID,
    created_by_operator_person_id UUID,
    revoked_at                    TIMESTAMPTZ,
    revoke_reason                 TEXT        NOT NULL DEFAULT '',
    revoked_by_membership_id      UUID,
    revoked_by_operator_person_id UUID,
    PRIMARY KEY (tenant_id, id),
    FOREIGN KEY (tenant_id, rendition_id) REFERENCES documents.renditions (tenant_id, id),
    CONSTRAINT documents_share_links_variant_check CHECK (variant IN ('print','share')),
    CONSTRAINT documents_share_links_token_check CHECK (octet_length(token_sha256) = 32),
    CONSTRAINT documents_share_links_reason_check CHECK (char_length(revoke_reason) <= 500),
    CONSTRAINT documents_share_links_creator_check CHECK (num_nonnulls(created_by_membership_id, created_by_operator_person_id) = 1)
);
CREATE UNIQUE INDEX uq_documents_share_links_token ON documents.share_links (token_sha256);
CREATE INDEX idx_documents_share_links_source
    ON documents.share_links (tenant_id, kind, source_id, created_at DESC, id DESC);

ALTER TABLE documents.files ENABLE ROW LEVEL SECURITY;
ALTER TABLE documents.files FORCE ROW LEVEL SECURITY;
CREATE POLICY documents_files_select ON documents.files FOR SELECT
    USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY documents_files_insert ON documents.files FOR INSERT
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

ALTER TABLE documents.renditions ENABLE ROW LEVEL SECURITY;
ALTER TABLE documents.renditions FORCE ROW LEVEL SECURITY;
CREATE POLICY documents_renditions_select ON documents.renditions FOR SELECT
    USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY documents_renditions_insert ON documents.renditions FOR INSERT
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

ALTER TABLE documents.share_links ENABLE ROW LEVEL SECURITY;
ALTER TABLE documents.share_links FORCE ROW LEVEL SECURITY;
CREATE POLICY documents_share_links_select ON documents.share_links FOR SELECT
    USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY documents_share_links_insert ON documents.share_links FOR INSERT
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY documents_share_links_update ON documents.share_links FOR UPDATE
    USING (tenant_id = app.current_tenant() OR app.is_platform())
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- A rollback never destroys business records (ADR 0071): it refuses while a file, a rendition or a
-- share link exists.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM documents.files) OR EXISTS (SELECT 1 FROM documents.renditions)
       OR EXISTS (SELECT 1 FROM documents.share_links) THEN
        RAISE EXCEPTION 'migration 20261230010001 down: uploaded files, renditions or share links exist (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;

DROP TABLE IF EXISTS documents.share_links;
DROP TABLE IF EXISTS documents.renditions;
DROP TABLE IF EXISTS documents.files;
DROP SCHEMA IF EXISTS documents;
-- +goose StatementEnd
