-- The supply console's bulk contact uploads (marketplace D15, Task 11).
--
-- An upload is the log of one bulk import of raw contacts (its file, who, when, how many rows landed) and, once, its approval: the
-- tier, sale limit and price the upload's open contacts are verified with. The contacts it created carry upload_id; their states are
-- the upload's progress (the upload is `open` with no approval, `approving` while an approved upload still holds open contacts,
-- `approved` when none is left), so nothing counts them twice.
-- Platform-only (the staff console). The id is the import id the browser minted for the file; a chunk of the import extends row_count
-- and created_count. Never deleted (ADR 0071; see the _kept migration).
-- +goose Up
-- +goose StatementBegin

CREATE TABLE IF NOT EXISTS platform.contact_uploads (
    id                           uuid        PRIMARY KEY,
    file_name                    varchar(255) NOT NULL CHECK (length(btrim(file_name)) > 0),
    row_count                    integer     NOT NULL DEFAULT 0 CHECK (row_count >= 0),
    created_count                integer     NOT NULL DEFAULT 0 CHECK (created_count >= 0 AND created_count <= row_count),
    uploaded_by_membership_id    uuid        NOT NULL,
    uploaded_at                  timestamptz NOT NULL,
    approval_tier                varchar(16),
    approval_sale_limit          integer     CHECK (approval_sale_limit IS NULL OR approval_sale_limit BETWEEN 1 AND 50),
    approval_price_override_paisa bigint     CHECK (approval_price_override_paisa IS NULL OR approval_price_override_paisa BETWEEN 0 AND 10000000),
    approval_reason              text        CHECK (approval_reason IS NULL OR length(approval_reason) BETWEEN 1 AND 500),
    approved_by_membership_id    uuid,
    approved_at                  timestamptz,
    CONSTRAINT contact_uploads_approval_whole CHECK (
        (approval_tier IS NULL AND approval_reason IS NULL AND approved_by_membership_id IS NULL AND approved_at IS NULL
         AND approval_sale_limit IS NULL AND approval_price_override_paisa IS NULL)
        OR (approval_tier IS NOT NULL AND approval_reason IS NOT NULL AND approved_by_membership_id IS NOT NULL AND approved_at IS NOT NULL))
);

ALTER TABLE platform.contact_uploads ENABLE ROW LEVEL SECURITY;
ALTER TABLE platform.contact_uploads FORCE  ROW LEVEL SECURITY;

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_policies WHERE schemaname = 'platform' AND tablename = 'contact_uploads'
                   AND policyname = 'cu_platform_only') THEN
        CREATE POLICY cu_platform_only ON platform.contact_uploads
            FOR ALL
            USING (app.is_platform())
            WITH CHECK (app.is_platform());
    END IF;
END
$$;

COMMENT ON TABLE platform.contact_uploads IS
    'A bulk upload of raw contacts: the import log (file, who, when, rows) and its one approval. Platform-only. Never deleted (ADR 0071).';

-- The list of uploads walks one index in time order either way (a backward scan serves the oldest-first sort).
CREATE INDEX IF NOT EXISTS idx_cu_uploaded ON platform.contact_uploads (uploaded_at DESC, id DESC);

ALTER TABLE platform.unverified_contacts
    ADD COLUMN IF NOT EXISTS upload_id uuid REFERENCES platform.contact_uploads(id);

-- An upload's contacts by state (the upload's progress, and the open ones the approval verifies in id order).
CREATE INDEX IF NOT EXISTS idx_uvc_upload ON platform.unverified_contacts (upload_id, state, id) WHERE upload_id IS NOT NULL;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        GRANT SELECT, INSERT, UPDATE ON platform.contact_uploads TO leadkart_app;
    END IF;
END
$$;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- A rollback never destroys business records (ADR 0071): it refuses while an upload exists.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM platform.contact_uploads) THEN
        RAISE EXCEPTION 'migration 20261229010004 down: contact uploads exist (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;

DROP INDEX IF EXISTS platform.idx_uvc_upload;
ALTER TABLE platform.unverified_contacts DROP COLUMN IF EXISTS upload_id;
DROP TABLE IF EXISTS platform.contact_uploads;
-- +goose StatementEnd
