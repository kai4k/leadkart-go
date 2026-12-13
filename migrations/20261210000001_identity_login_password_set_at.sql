-- LeadKart Go — when a login's password was set (ADR 0079 amendment, fix round 3, N1).
--
-- A sign-in attempt is registered on every current login of the person before its password is
-- checked (ADR 0068 D12). When one login accepts the password, the count the attempt put on the
-- others is undone ONLY when the accepting login's password was set before the start of the
-- lockout window: whoever controls a company's password (its admin) could otherwise cycle it
-- through guesses and test each against another company's login for free. Every password write
-- (the member's change, an admin's or staff's reset, an initial or temporary password) sets
-- password_set_at. Pre-launch, no backfill: a row that exists when this runs reads as set now (the
-- default), which only ever keeps an attempt counted (fails safe).

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE identity.membership_logins
    ADD COLUMN password_set_at timestamptz NOT NULL DEFAULT now();

COMMENT ON COLUMN identity.membership_logins.password_set_at IS 'When the password was last written (change, reset, initial or temporary password). An acceptance by a password set inside the lockout window never undoes an attempt counted on another login (ADR 0079 amendment fix round 3, N1).';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE identity.membership_logins
    DROP COLUMN IF EXISTS password_set_at;
-- +goose StatementEnd
