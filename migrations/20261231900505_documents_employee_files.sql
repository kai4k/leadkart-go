-- documents: employee documents (T24). A new purpose whose files may be a PDF (no width or height)
-- or a picture up to 8000 pixels a side, both up to 5 MiB. The letterhead limits are unchanged.

-- +goose Up
-- +goose StatementBegin
ALTER TABLE documents.files
    DROP CONSTRAINT documents_files_purpose_check,
    DROP CONSTRAINT documents_files_content_type_check,
    DROP CONSTRAINT documents_files_size_check,
    DROP CONSTRAINT documents_files_dimensions_check,
    ALTER COLUMN width DROP NOT NULL,
    ALTER COLUMN height DROP NOT NULL,
    ADD CONSTRAINT documents_files_purpose_check CHECK (purpose IN ('letterhead_logo','signature','employee_document')),
    ADD CONSTRAINT documents_files_content_type_check CHECK (
        content_type = 'image/png' OR (content_type = 'application/pdf' AND purpose = 'employee_document')),
    ADD CONSTRAINT documents_files_size_check CHECK (
        size_bytes BETWEEN 1 AND CASE WHEN purpose = 'employee_document' THEN 5242880 ELSE 1048576 END),
    ADD CONSTRAINT documents_files_dimensions_check CHECK (
        CASE WHEN content_type = 'application/pdf' THEN width IS NULL AND height IS NULL
             ELSE width IS NOT NULL AND height IS NOT NULL
              AND width BETWEEN 1 AND CASE WHEN purpose = 'employee_document' THEN 8000 ELSE 4096 END
              AND height BETWEEN 1 AND CASE WHEN purpose = 'employee_document' THEN 8000 ELSE 4096 END
        END);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- A rollback never destroys business records (ADR 0071): it refuses while an employee file exists.
DO $guard$
BEGIN
    PERFORM set_config('app.is_platform', 'true', true);
    IF EXISTS (SELECT 1 FROM documents.files WHERE purpose = 'employee_document') THEN
        RAISE EXCEPTION 'migration 20261231900505 down: employee documents exist (roll forward instead)';
    END IF;
    PERFORM set_config('app.is_platform', '', true);
END
$guard$;

ALTER TABLE documents.files
    DROP CONSTRAINT documents_files_purpose_check,
    DROP CONSTRAINT documents_files_content_type_check,
    DROP CONSTRAINT documents_files_size_check,
    DROP CONSTRAINT documents_files_dimensions_check,
    ALTER COLUMN width SET NOT NULL,
    ALTER COLUMN height SET NOT NULL,
    ADD CONSTRAINT documents_files_purpose_check CHECK (purpose IN ('letterhead_logo','signature')),
    ADD CONSTRAINT documents_files_content_type_check CHECK (content_type = 'image/png'),
    ADD CONSTRAINT documents_files_size_check CHECK (size_bytes BETWEEN 1 AND 1048576),
    ADD CONSTRAINT documents_files_dimensions_check CHECK (width BETWEEN 1 AND 4096 AND height BETWEEN 1 AND 4096);
-- +goose StatementEnd
