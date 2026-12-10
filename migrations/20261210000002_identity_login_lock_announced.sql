-- LeadKart Go — which lock of a login has been announced (ADR 0079 amendment, fix round 4, R3-1
-- and R3-3).
--
-- A sign-in attempt registers itself on each login before its password is checked (ADR 0068 D12)
-- and may lock it there; the lock is announced (identity.person_account_locked.v1) once the
-- attempt is over, and only when it still stands: an attempt whose acceptance undid its own lock
-- announces nothing (fix round 3, N4). The announcement runs on every exit after the registration,
-- detached from the request, so it may be asked twice for one lock (a retry after a commit whose
-- outcome was unknown). lock_announced_until is the locked_until whose event was written: one
-- statement announces a lock only when locked_until is still the attempt's own and differs from
-- it, and records it, so each lock is announced exactly once. Pre-launch, no backfill: NULL means
-- no lock announced, and every lock already in force was announced by the code before this one.

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE identity.membership_logins
    ADD COLUMN lock_announced_until timestamptz NULL;

COMMENT ON COLUMN identity.membership_logins.lock_announced_until IS 'The locked_until whose identity.person_account_locked.v1 event has been written; a lock is announced only while it stands and only once (ADR 0079 amendment fix round 4).';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE identity.membership_logins
    DROP COLUMN IF EXISTS lock_announced_until;
-- +goose StatementEnd
