-- LeadKart Go - the known browser: where a browser is trusted, and its failed-password counters (ADR 0079
-- amendment, "the known browser"; review finding F7; OWASP "device cookie").
--
-- WHY. A login's failed-attempt counter and lock (identity.membership_logins) are the address's, so
-- anyone who knows a person's email could keep that person locked out for good: ten wrong passwords,
-- then two more every 15 minutes, and the lock also refused the person's own step-up. A browser that
-- signed in as the email before holds a device token (an HMAC-signed random id, issued by every full
-- sign-in). The token alone proves nothing about any login (review C1: whoever could finish one sign-in
-- for an address would mint unlimited browsers and guess at the person's other logins outside their
-- locks). What makes a browser known is a trust row, on the server, per login and per password:
--
--   identity.login_device_trust     (login, browser, the password epoch it was trusted at, when)
--   identity.login_device_failures  (login, browser, failed count, last failure, lock)
--
-- A sign-in that opens a session records a trust row for each login whose own, settled password it
-- proved (never a temporary password, never a must-change login). At an attempt a login counts on the
-- browser's failure row only when its trust row's password epoch is the login's current password_set_at;
-- every other login counts on its own row, as for an unknown browser. A password change, an admin reset
-- or a temporary password moves password_set_at, so the trust ends by itself.
--
-- WHAT IS STORED. device_key = HMAC-SHA-256(key derived from the lockout key for this use alone, device
-- id): neither table holds a device id or anything that could be tested without the server secret. The
-- failure rows have the semantics of the identically named identity.membership_logins columns (the same
-- statement shape and rule, login.Counter). Rotating the lockout key restarts the counters and ends the
-- trust, as it restarts the phantom counter's (both are keyed by it); signing-key rotations touch neither.
--
-- RLS POSITION. As identity.membership_logins and identity.login_phantom_failures, which the
-- anonymous sign-in reads and writes with no tenant: no row-level security, access only through the
-- login path under the platform scope (internal/identity/adapters/sql/login_devices.sql).
--
-- GROWTH AND CLEARING. A right password deletes the browser's failure row (it is a counter, not a
-- record); a row whose window and lock have both passed is dead weight, and the existing login purge job
-- (identity.login_phantom_purge, the WORKER, every 5 minutes) deletes such rows in bounded batches through
-- idx_login_device_failures_last_failed. A trust row lives 180 days after its last renewal (the device
-- token's own lifetime) and the same job deletes older ones in bounded batches through
-- idx_login_device_trust_trusted_at. A company's admin reset of a login deletes that login's failure rows
-- (the primary key's leading column is the membership). These are counters and tokens' shadows, not
-- business records: deleting them is not deleting a record (ADR 0071).
--
-- Down drops both tables; the counters and the trust restart empty, nothing else depends on them.

-- +goose Up
-- arch-test:opt-out-rls (identity.login_device_failures and identity.login_device_trust are a known
--   browser's failed-password counter and trust on one login, read and written only by the anonymous
--   sign-in, the session step and the signed-in code routes under the platform scope: same position as
--   identity.membership_logins and identity.login_phantom_failures. See the RLS POSITION paragraph above.)
CREATE TABLE identity.login_device_failures (
    membership_id  uuid        NOT NULL REFERENCES identity.membership_logins (membership_id),
    device_key     bytea       NOT NULL CHECK (length(device_key) = 32),
    failed_count   integer     NOT NULL DEFAULT 0 CHECK (failed_count >= 0),
    last_failed_at timestamptz NULL,
    locked_until   timestamptz NULL,
    PRIMARY KEY (membership_id, device_key)
);

COMMENT ON TABLE identity.login_device_failures IS 'Failed-password counter of one known browser on one login (OWASP device cookie, ADR 0079 amendment). device_key = HMAC-SHA-256(derived key, device id): never a device id. Same rule and statement shape as identity.membership_logins'' counter. Deleted by a right password; purged by identity.login_phantom_purge; cleared per login by the company''s admin reset.';

-- The purge scans by age.
CREATE INDEX idx_login_device_failures_last_failed
    ON identity.login_device_failures (last_failed_at);

-- arch-test:opt-out-rls (see the note above the first table.)
CREATE TABLE identity.login_device_trust (
    membership_id   uuid        NOT NULL REFERENCES identity.membership_logins (membership_id),
    device_key      bytea       NOT NULL CHECK (length(device_key) = 32),
    password_set_at timestamptz NOT NULL,
    trusted_at      timestamptz NOT NULL,
    PRIMARY KEY (membership_id, device_key)
);

COMMENT ON TABLE identity.login_device_trust IS 'A known browser trusted on one login at one password epoch (OWASP device cookie, ADR 0079 amendment): the browser counts its wrong passwords apart on this login only while password_set_at is the login''s own. device_key = HMAC-SHA-256(derived key, device id). Kept 180 days after trusted_at (the last renewal); purged by identity.login_phantom_purge.';

-- The purge scans by age.
CREATE INDEX idx_login_device_trust_trusted_at
    ON identity.login_device_trust (trusted_at);

-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON identity.login_device_failures TO leadkart_app;
        GRANT SELECT, INSERT, UPDATE, DELETE ON identity.login_device_trust TO leadkart_app;
    END IF;
END
$$;
-- +goose StatementEnd

-- +goose Down
DROP TABLE IF EXISTS identity.login_device_trust;
DROP TABLE IF EXISTS identity.login_device_failures;
