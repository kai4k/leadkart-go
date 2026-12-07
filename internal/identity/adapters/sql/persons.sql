-- Person queries — identity.persons is non-RLS (global identity).
-- Email is globally unique; lookup by email is the entry point for login
-- + the email-change uniqueness checks per multi-tenancy.md "Identity model".

-- name: InsertPerson :exec
INSERT INTO identity.persons (
    id, email, first_name, last_name, password_hash, security_stamp,
    is_active, created_at,
    is_globally_suspended, global_suspension_reason, globally_suspended_at,
    created_by_person_id,
    must_change_password, failed_login_count, locked_until, last_failed_login_at,
    current_session_id, temporary_password_expires_at
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8,
    $9, $10, $11,
    $12,
    $13, $14, $15, $16,
    $17, $18
);

-- name: InsertPersons :exec
-- The bulk import's persons (plan 2026-12-07): one multi-row statement for a whole chunk.
-- INSERT ... SELECT FROM unnest, never COPY (COPY FROM is refused on row-level-security
-- tables; persons is global, but the import writes every table the same way). An empty
-- password hash is NULL: an imported person has no credential until activation. Every
-- column a brand-new person can carry is listed; the rest keep their defaults
-- (not suspended, no failed logins, no lock, no session).
INSERT INTO identity.persons (
    id, email, first_name, last_name, password_hash, security_stamp,
    is_active, created_at, must_change_password, temporary_password_expires_at
)
SELECT u.id, u.email, u.first_name, u.last_name, NULLIF(u.password_hash, ''), u.security_stamp,
       u.is_active, u.created_at, u.must_change_password, u.temporary_password_expires_at
FROM   (SELECT unnest(sqlc.arg(ids)::uuid[]) AS id,
               unnest(sqlc.arg(emails)::text[]) AS email,
               unnest(sqlc.arg(first_names)::text[]) AS first_name,
               unnest(sqlc.arg(last_names)::text[]) AS last_name,
               unnest(sqlc.arg(password_hashes)::text[]) AS password_hash,
               unnest(sqlc.arg(security_stamps)::uuid[]) AS security_stamp,
               unnest(sqlc.arg(is_actives)::boolean[]) AS is_active,
               unnest(sqlc.arg(created_ats)::timestamptz[]) AS created_at,
               unnest(sqlc.arg(must_change_passwords)::boolean[]) AS must_change_password,
               unnest(sqlc.arg(temporary_password_expires_ats)::timestamptz[]) AS temporary_password_expires_at) AS u;

-- name: GetPersonByID :one
SELECT id, email, first_name, last_name, password_hash, security_stamp,
       is_active, created_at,
       is_globally_suspended, global_suspension_reason, globally_suspended_at,
       created_by_person_id,
       must_change_password, failed_login_count, locked_until, last_failed_login_at,
       current_session_id, temporary_password_expires_at
FROM   identity.persons
WHERE  id = $1;

-- name: GetPersonByIDForUpdate :one
-- The aggregate-writer load (UpdateByID): takes the row lock so every writer of
-- a person serialises on it (UpdatePerson rewrites every column from the
-- loaded snapshot, so an unlocked load can write back a stale password hash,
-- stamp or suspension). FOR NO KEY UPDATE: conflicts with other writers but not
-- with the FOR KEY SHARE a foreign-key check takes (memberships, refresh
-- families referencing the person).
SELECT id, email, first_name, last_name, password_hash, security_stamp,
       is_active, created_at,
       is_globally_suspended, global_suspension_reason, globally_suspended_at,
       created_by_person_id,
       must_change_password, failed_login_count, locked_until, last_failed_login_at,
       current_session_id, temporary_password_expires_at
FROM   identity.persons
WHERE  id = $1
FOR NO KEY UPDATE;

-- name: GetPersonByIDForShare :one
-- The login's session-insert check (fix round 12, item 1): reads the credential
-- under a SHARE lock in the transaction that inserts the new refresh family.
-- FOR SHARE conflicts with the FOR NO KEY UPDATE every password writer takes, so
-- the read waits for a change that is committing and then sees its result; a change
-- that starts afterwards waits for this transaction (which ends right after the
-- family insert) and then revokes the family it finds. Two logins of one person
-- serialise on the success clear's lock, which the same transaction takes first.
-- Lock order: person (no key update, share) -> the NEW family row -> (one device at
-- a time, ADR 0068 D15) the person's current session, under the lock already held ->
-- each OTHER active family of the person, revoked.
SELECT id, email, first_name, last_name, password_hash, security_stamp,
       is_active, created_at,
       is_globally_suspended, global_suspension_reason, globally_suspended_at,
       created_by_person_id,
       must_change_password, failed_login_count, locked_until, last_failed_login_at,
       current_session_id, temporary_password_expires_at
FROM   identity.persons
WHERE  id = $1
FOR SHARE;

-- name: GetPersonsByIDs :many
-- Batched hydration — single round-trip via `id = ANY(...)` instead of
-- N GetPersonByID calls. Column list mirrors GetPersonByID exactly so
-- it reuses the IdentityPerson model.
SELECT id, email, first_name, last_name, password_hash, security_stamp,
       is_active, created_at,
       is_globally_suspended, global_suspension_reason, globally_suspended_at,
       created_by_person_id,
       must_change_password, failed_login_count, locked_until, last_failed_login_at,
       current_session_id, temporary_password_expires_at
FROM   identity.persons
WHERE  id = ANY(sqlc.arg(ids)::uuid[]);

-- name: GetPersonByEmail :one
SELECT id, email, first_name, last_name, password_hash, security_stamp,
       is_active, created_at,
       is_globally_suspended, global_suspension_reason, globally_suspended_at,
       created_by_person_id,
       must_change_password, failed_login_count, locked_until, last_failed_login_at,
       current_session_id, temporary_password_expires_at
FROM   identity.persons
WHERE  email = $1;

-- name: GetPersonsByEmailsForKeyShare :many
-- The bulk import's lookup of the people a chunk names (plan 2026-12-07): one probe of the
-- unique email index per address, read FOR KEY SHARE, in id order, so a person the import
-- joins keeps their address (an email change is a key update) and stays until the import's
-- transaction ends. KEY SHARE, not SHARE: it does not conflict with the FOR NO KEY UPDATE
-- every other person writer takes (sign-in, activation, a credential issue, the person change
-- guard), so a chunk naming 500 people never waits for, or holds up, those writers, and an
-- activation of several of them in another company cannot deadlock with it. Same columns as
-- GetPersonByID.
SELECT id, email, first_name, last_name, password_hash, security_stamp,
       is_active, created_at,
       is_globally_suspended, global_suspension_reason, globally_suspended_at,
       created_by_person_id,
       must_change_password, failed_login_count, locked_until, last_failed_login_at,
       current_session_id, temporary_password_expires_at
FROM   identity.persons
WHERE  email = ANY(sqlc.arg(emails)::text[])
ORDER  BY id
FOR KEY SHARE;

-- name: GetPersonAndActiveMembershipsByEmail :many
-- Single-roundtrip auth-routing lookup for the login flow: the Person by
-- email with every company they are Active in (ADR 0079: one person may be
-- Active in several), one row per Active membership, named and with the
-- company's status. LEFT JOIN so a Person without an Active Membership
-- still surfaces as one row with NULL membership columns; the login handler
-- maps that to the same generic invalid_credentials response. Every login
-- branch runs this one query, whatever it finds.
--
-- Ordered by the company's display name (case-insensitive) then the
-- membership id, the order the company choice lists them in. Roles and
-- permission overrides are read separately, only once the password
-- verified (LoadMembership).
SELECT p.id                              AS person_id,
       p.email,
       p.first_name,
       p.last_name,
       p.password_hash,
       p.security_stamp,
       p.is_active,
       p.created_at                      AS person_created_at,
       p.is_globally_suspended,
       p.global_suspension_reason,
       p.globally_suspended_at,
       p.created_by_person_id,
       p.must_change_password,
       p.failed_login_count,
       p.locked_until,
       p.last_failed_login_at,
       p.current_session_id,
       p.temporary_password_expires_at,
       m.id                              AS membership_id,
       m.tenant_id,
       t.slug                            AS tenant_slug,
       t.display_name                    AS tenant_display_name,
       t.status                          AS tenant_status
FROM   identity.persons p
LEFT   JOIN identity.tenant_memberships m
       ON  m.person_id = p.id AND m.status = 'active'
LEFT   JOIN identity.tenants t
       ON  t.id = m.tenant_id
WHERE  p.email = $1
ORDER  BY lower(t.display_name), m.id;

-- name: UpdatePerson :exec
-- General-purpose update covering ChangePassword, the admin reset, an email
-- change, global suspension / lift and the lockout-state transitions on the
-- self-contained Login success path. Repository writes whatever the aggregate
-- currently says.
UPDATE identity.persons
SET    email                            = $2,
       first_name                       = $3,
       last_name                        = $4,
       password_hash                    = $5,
       security_stamp                   = $6,
       is_active                        = $7,
       is_globally_suspended            = $8,
       global_suspension_reason         = $9,
       globally_suspended_at            = $10,
       must_change_password             = $11,
       failed_login_count               = $12,
       locked_until                     = $13,
       last_failed_login_at             = $14,
       current_session_id               = $15,
       temporary_password_expires_at    = $16
WHERE  id = $1;

-- name: RegisterPersonSuccessfulLogin :one
-- The success half of the lockout (ADR 0068 D12). A login registers its attempt
-- BEFORE it verifies (RegisterPersonFailedLogin), so a correct password has to
-- undo that count - and it must never undo a LOCK: the row is locked, and the
-- counters are cleared only when no lock is in force at sqlc.arg(now) - or the lock
-- in force is sqlc.narg(own_lock), the one this very attempt's registration set when
-- it crossed the threshold (NULL for every other attempt), so that nine wrong
-- passwords plus the right one still sign in while a right password arriving after
-- SOMEONE ELSE's lock never does. Zero
-- cleared = a concurrent failure locked the account while this attempt was being
-- verified; the caller answers 423 with the returned lock and opens no session.
-- Returns what the row held before the clear, so the caller can tell a real
-- unlock from the attempt's own count.
WITH cur AS (
    SELECT t.id, t.failed_login_count, t.locked_until
    FROM   identity.persons AS t
    WHERE  t.id = sqlc.arg(id)
    FOR NO KEY UPDATE OF t
), cleared AS (
    UPDATE identity.persons p
    SET    failed_login_count   = 0,
           locked_until         = NULL,
           last_failed_login_at = NULL
    FROM   cur
    WHERE  p.id = cur.id
      AND  (cur.locked_until IS NULL
            OR cur.locked_until <= sqlc.arg(now)::timestamptz
            OR cur.locked_until = sqlc.narg(own_lock)::timestamptz)
    RETURNING p.id
)
SELECT cur.failed_login_count AS prev_failed_count,
       cur.locked_until       AS prev_locked_until,
       EXISTS (SELECT 1 FROM cleared) AS cleared
FROM   cur;


-- name: RegisterPersonFailedLogin :one
-- ONE atomic statement decides the failed-login count and the lock (ADR 0068
-- D12). The old flow read the row, bumped the counter in Go ~30 ms of argon2
-- later and wrote an absolute value, so concurrent wrong passwords lost updates
-- and a batch could guess past the lock. Here the row is locked FOR NO KEY UPDATE
-- (compatible with the key-share lock a login's refresh-family insert takes; it conflicts with the FOR SHARE the login's session insert takes, which is why the two never share a transaction), the
-- new count and lock are computed from the locked version, and the caller decides
-- "locked" from the RETURNING row.
--
-- Mirrors person.RegisterFailedLogin exactly (a parity test pins it): the window
-- resets the count to 1 when the previous failure is OLDER than sqlc.arg(window_secs); a
-- lock still in force is kept; otherwise reaching sqlc.arg(max_failed) locks for
-- sqlc.arg(lock_secs); an expired lock is cleared only when the window has elapsed.
-- prev_locked_until lets the repository emit the account-locked event only for
-- the attempt that actually crossed the threshold.
UPDATE identity.persons p
SET    failed_login_count   = c.cnt,
       last_failed_login_at = sqlc.arg(now)::timestamptz,
       locked_until         = CASE
           WHEN c.prev_locked > sqlc.arg(now)::timestamptz THEN c.prev_locked
           WHEN c.cnt >= sqlc.arg(max_failed)::int         THEN sqlc.arg(now)::timestamptz + (sqlc.arg(lock_secs)::float8 * interval '1 second')
           WHEN c.elapsed                         THEN NULL
           ELSE c.prev_locked
       END
FROM (
    SELECT s.id, s.prev_locked, s.elapsed,
           CASE WHEN s.elapsed THEN 1 ELSE s.cur_count + 1 END AS cnt
    FROM (
        SELECT cur.id,
               cur.locked_until       AS prev_locked,
               cur.failed_login_count AS cur_count,
               (cur.last_failed_login_at IS NOT NULL
                AND cur.last_failed_login_at < sqlc.arg(now)::timestamptz - (sqlc.arg(window_secs)::float8 * interval '1 second')) AS elapsed
        FROM   identity.persons AS cur
        WHERE  cur.id = sqlc.arg(id)
        FOR NO KEY UPDATE OF cur
    ) s
) c
WHERE  p.id = c.id
RETURNING p.failed_login_count, p.last_failed_login_at, p.locked_until, c.prev_locked AS prev_locked_until;


-- name: SearchPersonsByText :many
-- Cross-tenant person search per ADR 0040 (pg_trgm). Backed by
-- idx_persons_search_trgm (GIN over lower(email||' '||first_name||
-- ' '||last_name) WHERE is_active).
--
-- Operator-only path (caller must run under TxScopePlatform).
-- similarity() ranking — closer trigram overlap surfaces first.
-- Caller-supplied query string is the raw operator input;
-- callers MUST bound length at the HTTP boundary (2-100 chars
-- per the omni-search contract) — anything outside is rejected
-- 400 before reaching this query.
SELECT id, email, first_name, last_name, created_at,
       similarity(
           lower(email) || ' ' || lower(first_name) || ' ' || lower(last_name),
           lower(sqlc.arg(query))
       ) AS rank
FROM   identity.persons
WHERE  is_active
AND    (lower(email) || ' ' || lower(first_name) || ' ' || lower(last_name))
       ILIKE '%' || lower(sqlc.arg(query)) || '%'
ORDER  BY rank DESC, id DESC
LIMIT  sqlc.arg('limit');

-- name: ListPersonNamesByIDs :many
-- C4-2: display-name parts of the people asked (LeadKart staff on the platform trail, the caller on
-- their own feed), one primary-key probe each. persons is global, not behind row-level security.
SELECT id, first_name, last_name
FROM   identity.persons
WHERE  id = ANY(sqlc.arg(person_ids)::uuid[]);
