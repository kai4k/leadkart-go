-- LeadKart Go — drop identity.membership_logins.lock_announced_until (PBI-100, ADR 0079).
-- No query reads or writes it (PBI-100 listed it for removal).

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE identity.membership_logins
    DROP COLUMN lock_announced_until;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE identity.membership_logins
    ADD COLUMN lock_announced_until timestamptz NULL;
-- +goose StatementEnd
