-- Documents are printed by the web from data (PBI-85, ADR 0097): no PDF is archived, and a share link points
-- at the record instead of a stored file. Links made before this opened a file, so they are dropped.

-- +goose Up
TRUNCATE documents.share_links;
ALTER TABLE documents.share_links
    DROP COLUMN rendition_id,
    DROP COLUMN variant,
    ADD COLUMN params_from text NOT NULL DEFAULT '' CHECK (char_length(params_from) <= 10),
    ADD COLUMN params_to   text NOT NULL DEFAULT '' CHECK (char_length(params_to) <= 10);
DROP TABLE documents.renditions;

-- +goose Down
-- The dropped PDFs cannot be rebuilt: the old shape comes back empty. Refuses while a share link exists, since
-- none can point at a rendition (ADR 0071).
-- +goose StatementBegin
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM documents.share_links) THEN
        RAISE EXCEPTION 'migration 20261231901000 down: share links exist (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;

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

ALTER TABLE documents.renditions ENABLE ROW LEVEL SECURITY;
ALTER TABLE documents.renditions FORCE ROW LEVEL SECURITY;
CREATE POLICY documents_renditions_select ON documents.renditions FOR SELECT
    USING (tenant_id = app.current_tenant() OR app.is_platform());
CREATE POLICY documents_renditions_insert ON documents.renditions FOR INSERT
    WITH CHECK (tenant_id = app.current_tenant() OR app.is_platform());

ALTER TABLE documents.share_links
    DROP COLUMN params_from,
    DROP COLUMN params_to,
    ADD COLUMN rendition_id UUID NOT NULL,
    ADD COLUMN variant      TEXT NOT NULL,
    ADD CONSTRAINT documents_share_links_variant_check CHECK (variant IN ('print','share')),
    ADD FOREIGN KEY (tenant_id, rendition_id) REFERENCES documents.renditions (tenant_id, id);

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        REVOKE UPDATE, DELETE ON documents.renditions FROM leadkart_app;
    END IF;
END
$$;
-- +goose StatementEnd
