-- LeadKart Go - failed-password counters of known browsers (ADR 0079 amendment, "the known browser";
-- review finding F7; OWASP "device cookie").
--
-- WHY. A login's failed-attempt counter and lock (identity.membership_logins) are the address's, so
-- anyone who knows a person's email could keep that person locked out for good: ten wrong passwords,
-- then two more every 15 minutes, and the lock also refused the person's own step-up. A browser that
-- signed in as the email before now holds a device token (an HMAC-signed random id, issued by every
-- full sign-in) and counts its wrong passwords on its own rows here; it neither reads nor writes the
-- login's own count or lock. Strangers lock only strangers (the unknown browsers still share the
-- login's count: the way out for them is the company's admin reset, or a browser that is known).
--
-- WHAT IS STORED. One row per (login, browser): the failed count, the last failure and the lock, with
-- exactly the semantics of the identically named identity.membership_logins columns (the same
-- statement shape and the same rule, login.Counter). device_key is HMAC-SHA-256(key derived from the
-- signing secret for this use alone, device id): the table holds neither a device id nor anything
-- that could be tested without the server secret. Rotating the signing secret restarts the counters,
-- as it restarts the phantom counter's.
--
-- RLS POSITION. As identity.membership_logins and identity.login_phantom_failures, which the
-- anonymous sign-in reads and writes with no tenant: no row-level security, access only through the
-- login path under the platform scope (internal/identity/adapters/sql/login_devices.sql).
--
-- GROWTH AND CLEARING. A failing attempt from a known browser touches one row per login it was tried
-- on. A row whose window and lock have both passed (or that a clear zeroed) is dead weight: the
-- existing login purge job (identity.login_phantom_purge, the WORKER, every 5 minutes) deletes such
-- rows in bounded batches through idx_login_device_failures_last_failed. A company's admin reset of a
-- login deletes that login's rows (the primary key's leading column is the membership). These are
-- counters, not business records: deleting them is not deleting a record (ADR 0071).
--
-- Down drops the table; the counters restart empty, nothing else depends on it.

-- +goose Up
-- arch-test:opt-out-rls (identity.login_device_failures is a known browser's failed-password counter
--   of one login, read and written only by the anonymous sign-in and the signed-in code routes under
--   the platform scope: same position as identity.membership_logins and identity.login_phantom_failures.
--   See the RLS POSITION paragraph above.)
CREATE TABLE identity.login_device_failures (
    membership_id  uuid        NOT NULL REFERENCES identity.membership_logins (membership_id),
    device_key     bytea       NOT NULL CHECK (length(device_key) = 32),
    failed_count   integer     NOT NULL DEFAULT 0 CHECK (failed_count >= 0),
    last_failed_at timestamptz NULL,
    locked_until   timestamptz NULL,
    PRIMARY KEY (membership_id, device_key)
);

COMMENT ON TABLE identity.login_device_failures IS 'Failed-password counter of one known browser on one login (OWASP device cookie, ADR 0079 amendment). device_key = HMAC-SHA-256(derived key, device id): never a device id. Same rule and statement shape as identity.membership_logins'' counter. Purged by identity.login_phantom_purge; cleared per login by the company''s admin reset.';

-- The purge scans by age.
CREATE INDEX idx_login_device_failures_last_failed
    ON identity.login_device_failures (last_failed_at);

-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'leadkart_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON identity.login_device_failures TO leadkart_app;
    END IF;
END
$$;
-- +goose StatementEnd

-- +goose Down
DROP TABLE IF EXISTS identity.login_device_failures;
