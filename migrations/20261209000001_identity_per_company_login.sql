-- LeadKart Go — a login is (company, email) (ADR 0079 amendment, 2026-12-09; owner: "Email +
-- Company matters. If he is imported in 2 companies he can get a drop down and select the company
-- to login to.").
--
-- WHY. One password and one security stamp per person, shared by every company the person
-- belongs to, let one company's admin set, reset or rotate a credential another company relies
-- on (the re-review's takeover chain: Y imports P, X adds P and types P's password, Y's
-- activation kept it, X's admin signs in as P inside Y). Each membership now has its own login.
--
-- WHAT.
--   * identity.membership_logins: one row per membership that has (or had) a login: the
--     Argon2id hash (NULL: no password yet, an imported member awaiting activation), the
--     membership's security stamp (every access token of that membership carries it), the
--     forced change and the temporary password's lifetime. Keyed by the membership; a
--     membership with no row has no login (the row is written with the first credential or
--     stamp rotation). The person (one row per email) keeps the lockout (a failure counts
--     against the email, a lock blocks every membership) and the one current session.
--   * identity.persons loses password_hash, security_stamp, must_change_password and
--     temporary_password_expires_at (dropped per this ADR 0079 amendment).
--   * identity.refresh_token_families gains the memberships whose password the sign-in proved
--     and their stamps then (proven_membership_ids, proven_stamps): a company switch goes only
--     to one of them, while its stamp is unchanged.
--
-- No data change (pre-launch): no credential is carried over; a development database is
-- recreated (BFF_API_CHANGES 5q).
--
-- RLS. Like identity.persons, which held these columns, the table is read across tenants by the
-- anonymous sign-in and is not tenant-scoped; access is the application's (the login commands).

-- +goose Up
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

-- arch-test:opt-out-rls (identity.membership_logins holds the per-company credential the
--   anonymous sign-in reads across tenants, as identity.persons held it before ADR 0079's
--   2026-12-09 amendment; keyed by the membership, which is RLS-scoped.)
CREATE TABLE identity.membership_logins (
    membership_id                 uuid        PRIMARY KEY REFERENCES identity.tenant_memberships (id),
    password_hash                 text        NULL CHECK (password_hash IS NULL OR length(password_hash) >= 40),
    security_stamp                uuid        NOT NULL,
    must_change_password          boolean     NOT NULL DEFAULT false,
    temporary_password_expires_at timestamptz NULL,
    updated_at                    timestamptz NOT NULL,
    CONSTRAINT chk_membership_logins_temporary_password_must_change
        CHECK (temporary_password_expires_at IS NULL OR must_change_password),
    CONSTRAINT chk_membership_logins_must_change_has_password
        CHECK (NOT must_change_password OR password_hash IS NOT NULL)
);

COMMENT ON TABLE identity.membership_logins IS 'ADR 0079 amendment 2026-12-09: the login of one membership (company + email): password hash, security stamp, forced change, temporary-password lifetime. Never deleted.';

-- ADR 0079 amendment 2026-12-09: the credential moved to identity.membership_logins.
ALTER TABLE identity.persons
    DROP CONSTRAINT IF EXISTS chk_persons_temporary_password_must_change;
ALTER TABLE identity.persons
    DROP COLUMN password_hash,
    DROP COLUMN security_stamp,
    DROP COLUMN must_change_password,
    DROP COLUMN temporary_password_expires_at;

ALTER TABLE identity.refresh_token_families
    ADD COLUMN proven_membership_ids uuid[] NOT NULL DEFAULT '{}',
    ADD COLUMN proven_stamps         uuid[] NOT NULL DEFAULT '{}',
    ADD CONSTRAINT chk_refresh_token_families_proven
        CHECK (cardinality(proven_membership_ids) = cardinality(proven_stamps));

COMMENT ON COLUMN identity.refresh_token_families.proven_membership_ids IS 'The memberships whose password the sign-in that opened this session (or the session it was switched from) proved; a company switch goes only to one of them (ADR 0079 amendment 2026-12-09).';
COMMENT ON COLUMN identity.refresh_token_families.proven_stamps IS 'The security stamp of each proven membership when it was proved, in the same order: a switch is refused once the stamp moved.';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET LOCAL lock_timeout = '5s';

ALTER TABLE identity.refresh_token_families
    DROP CONSTRAINT IF EXISTS chk_refresh_token_families_proven,
    DROP COLUMN IF EXISTS proven_stamps,
    DROP COLUMN IF EXISTS proven_membership_ids;

ALTER TABLE identity.persons
    ADD COLUMN password_hash                 text        NULL,
    ADD COLUMN security_stamp                uuid        NOT NULL DEFAULT gen_random_uuid(),
    ADD COLUMN must_change_password          boolean     NOT NULL DEFAULT false,
    ADD COLUMN temporary_password_expires_at timestamptz NULL;
ALTER TABLE identity.persons
    ADD CONSTRAINT chk_persons_temporary_password_must_change
        CHECK (temporary_password_expires_at IS NULL OR must_change_password);

DROP TABLE IF EXISTS identity.membership_logins;
-- +goose StatementEnd
