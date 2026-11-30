-- LeadKart Go - the person's one signed-in device (owner decision 2026-11-29).
--
-- WHY. "1 person can login from 1 device at a time only. If he tries to sign in from
-- other device sign out from other one." A sign-in makes its refresh-token family the
-- person's current session (person.Person.StartSession, in the login's session
-- transaction) and revokes every other family of the person. Every access token names
-- its family (family_id); authn compares it with this column on every authenticated
-- request (through the same cached read as the security stamp, so no extra round trip),
-- and a token of any other session answers 401 session_replaced at once, not when it
-- expires.
--
-- WHAT. One nullable uuid on identity.persons: the id of the refresh-token family the
-- person's last sign-in opened. No foreign key: the family row is inserted in the same
-- transaction, and a family is never deleted (revoked families are kept for the audit).
-- NULL until the person first signs in. Pre-launch: no backfill; a session opened
-- before this column existed is refused at its next request or refresh and signs in
-- again.
--
-- GRANTS. identity.persons already carries the application role's table-level DML
-- (20260606000001 + default privileges); a new column inherits it.
--
-- LOCKING. A nullable column without a default is a catalogue-only change (no table
-- rewrite, no scan); SET LOCAL lock_timeout makes the migration fail fast, and roll
-- back whole, when the table is busy.
--
-- Up adds the column; Down drops it (every session is then refused until the column
-- is back and the person signs in again).

-- +goose Up
SET LOCAL lock_timeout = '5s';

ALTER TABLE identity.persons
    ADD COLUMN current_session_id uuid;

COMMENT ON COLUMN identity.persons.current_session_id IS 'The refresh-token family of the person''s one signed-in device (one device at a time); an access token of any other family is refused with session_replaced. NULL until the first sign-in.';

-- +goose Down
SET LOCAL lock_timeout = '5s';

ALTER TABLE identity.persons
    DROP COLUMN IF EXISTS current_session_id;
