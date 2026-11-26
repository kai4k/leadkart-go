-- G5b C5-1: optimistic concurrency on the five tenant sections.
--
-- version counts the section edits (profile, statutory, admin contact, settings, display preferences)
-- that changed something. A section PATCH that carries expected_version is refused (409
-- tenant_version_conflict) when it is not the stored value, so two admins editing one company cannot
-- silently overwrite each other. 0 for a company never edited.
--
-- Additive; no row is rewritten beyond the default.

-- +goose Up
-- +goose StatementBegin

ALTER TABLE identity.tenants ADD COLUMN version bigint NOT NULL DEFAULT 0 CHECK (version >= 0);

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

ALTER TABLE identity.tenants DROP COLUMN IF EXISTS version;

-- +goose StatementEnd
