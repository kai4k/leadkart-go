-- The employment record on a member (PBI-28, people-go plan 2026-12-17): the HR joining date and the
-- employment type. joined_at stays when the account was created; designation and reports_to exist.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE identity.tenant_memberships
    ADD COLUMN joined_on date,
    ADD COLUMN employment_type text NOT NULL DEFAULT ''
        CONSTRAINT chk_memberships_employment_type
        CHECK (employment_type IN ('', 'full_time', 'part_time', 'contract', 'intern'));
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE identity.tenant_memberships
    DROP COLUMN employment_type,
    DROP COLUMN joined_on;
-- +goose StatementEnd
