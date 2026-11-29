-- LeadKart Go - when the pending password reset was requested (login-limit review LLR-M4).
--
-- WHY. One person gets at most one reset email a minute, however many clients ask
-- (person.PasswordResetResendInterval; the shape of Supabase Auth's recovery_sent_at and
-- its per-user frequency). The per-(address, account) rate limit in front of the route
-- is per address and fails open when its key map is full, so without a per-person
-- record a botnet holding that map full could email-bomb one person at each address's
-- ceiling rate. The aggregate decides from this instant; a repeat inside the interval
-- writes nothing and sends nothing, and the answer is unchanged (no enumeration).
--
-- WHAT. One nullable column on identity.persons next to password_reset_token_hash /
-- password_reset_expires_at: the instant the CURRENT pending reset was requested. A
-- new request writes it with the new hash; a confirmed, cancelled or expired reset
-- clears the whole pending state and the repository writes NULL. Pre-launch: no
-- backfill. A pending reset without it (none recorded) holds no resend back.
--
-- GRANTS. identity.persons already carries the application role's table-level DML
-- (20260606000001 + default privileges); a new column inherits it, so no GRANT is
-- needed and the start-up privilege check (pg.VerifyApplicationPrivileges) is
-- unaffected.
--
-- LOCKING. A nullable column without a default is a catalogue-only change (no table
-- rewrite, no scan); SET LOCAL lock_timeout makes the migration fail fast, and roll
-- back whole, when the table is busy instead of queueing behind a long transaction and
-- stalling every login behind it.
--
-- Up adds the column; Down drops it (losing it only lets the next request send at once).

-- +goose Up
SET LOCAL lock_timeout = '5s';

ALTER TABLE identity.persons
    ADD COLUMN password_reset_requested_at timestamptz;

COMMENT ON COLUMN identity.persons.password_reset_requested_at IS 'When the pending password reset was requested (its email sent); a repeat inside person.PasswordResetResendInterval sends nothing. NULL when no reset is pending.';

-- +goose Down
SET LOCAL lock_timeout = '5s';

ALTER TABLE identity.persons
    DROP COLUMN IF EXISTS password_reset_requested_at;
