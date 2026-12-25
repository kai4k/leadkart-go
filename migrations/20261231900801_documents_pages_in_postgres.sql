-- +goose Up
-- Printed documents are HTML pages and uploaded pictures live in the database; there is no object
-- store (ADR 0097). The product is pre-launch, so what pointed at stored objects is dropped with them.
TRUNCATE documents.share_links, documents.renditions, documents.files, identity.employee_documents;

ALTER TABLE documents.files
    DROP COLUMN object_key,
    ADD COLUMN content BYTEA NOT NULL;

ALTER TABLE documents.renditions
    DROP COLUMN object_key,
    DROP COLUMN page_count,
    ADD COLUMN content BYTEA NOT NULL,
    -- Dropping page_count dropped the old check with it.
    ADD CONSTRAINT documents_renditions_size_check CHECK (size_bytes > 0);

-- +goose Down
-- Refuses while a row exists (ADR 0071): the new NOT NULL columns have no default.
ALTER TABLE documents.files
    DROP COLUMN content,
    ADD COLUMN object_key TEXT NOT NULL;

ALTER TABLE documents.renditions
    DROP COLUMN content,
    DROP CONSTRAINT documents_renditions_size_check,
    ADD COLUMN object_key TEXT NOT NULL,
    ADD COLUMN page_count INTEGER NOT NULL,
    ADD CONSTRAINT documents_renditions_size_check CHECK (size_bytes > 0 AND page_count > 0);
