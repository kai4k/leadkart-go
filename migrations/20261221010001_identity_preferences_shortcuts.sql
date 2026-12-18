-- Single-key shortcuts on or off, kept with the person's look (PUT /api/v1/auth/me/preferences).
-- Default on: a person who never turned them off keeps them.

-- +goose Up
-- +goose StatementBegin

ALTER TABLE identity.person_preferences
    ADD COLUMN shortcuts boolean NOT NULL DEFAULT true;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

ALTER TABLE identity.person_preferences DROP COLUMN IF EXISTS shortcuts;

-- +goose StatementEnd
