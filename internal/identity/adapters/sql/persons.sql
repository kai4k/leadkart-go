-- Person queries — identity.persons is non-RLS (global identity).
-- Email is globally unique; lookup by email is the entry point for login
-- + the email-change uniqueness checks per multi-tenancy.md "Identity model".

-- name: InsertPerson :exec
INSERT INTO identity.persons (
    id, email, first_name, last_name,
    is_active, created_at,
    is_globally_suspended, global_suspension_reason, globally_suspended_at,
    created_by_person_id,
    current_sessions
) VALUES (
    $1, $2, $3, $4, $5, $6,
    $7, $8, $9,
    $10,
    $11
);

-- name: InsertPersons :exec
-- The bulk import's persons (plan 2026-12-07): one multi-row statement for a whole chunk.
-- INSERT ... SELECT FROM unnest, never COPY (COPY FROM is refused on row-level-security
-- tables; persons is global, but the import writes every table the same way). A person holds
-- no credential (ADR 0079 amendment: the login is the membership's). Every column a brand-new
-- person can carry is listed; the rest keep their defaults (not suspended, no session).
INSERT INTO identity.persons (
    id, email, first_name, last_name, is_active, created_at
)
SELECT u.id, u.email, u.first_name, u.last_name, u.is_active, u.created_at
FROM   (SELECT unnest(sqlc.arg(ids)::uuid[]) AS id,
               unnest(sqlc.arg(emails)::text[]) AS email,
               unnest(sqlc.arg(first_names)::text[]) AS first_name,
               unnest(sqlc.arg(last_names)::text[]) AS last_name,
               unnest(sqlc.arg(is_actives)::boolean[]) AS is_active,
               unnest(sqlc.arg(created_ats)::timestamptz[]) AS created_at) AS u;

-- name: GetPersonByID :one
SELECT id, email, first_name, last_name,
       is_active, created_at,
       is_globally_suspended, global_suspension_reason, globally_suspended_at,
       created_by_person_id,
       current_sessions
FROM   identity.persons
WHERE  id = $1;

-- name: GetPersonByIDForUpdate :one
-- The aggregate-writer load (UpdateByID): takes the row lock so every writer of
-- a person serialises on it (UpdatePerson rewrites every column from the
-- loaded snapshot, so an unlocked load can write back a stale email, session
-- or suspension). FOR NO KEY UPDATE: conflicts with other writers but not
-- with the FOR KEY SHARE a foreign-key check takes (memberships, refresh
-- families referencing the person).
SELECT id, email, first_name, last_name,
       is_active, created_at,
       is_globally_suspended, global_suspension_reason, globally_suspended_at,
       created_by_person_id,
       current_sessions
FROM   identity.persons
WHERE  id = $1
FOR NO KEY UPDATE;

-- name: GetPersonByIDForKeyShare :one
-- The lock a foreign key to the person takes, taken early by a writer that must hold it before
-- it locks another person (the guard's ascending order). Same columns as GetPersonByID.
SELECT id, email, first_name, last_name,
       is_active, created_at,
       is_globally_suspended, global_suspension_reason, globally_suspended_at,
       created_by_person_id,
       current_sessions
FROM   identity.persons
WHERE  id = $1
FOR KEY SHARE;

-- name: GetPersonByIDExclusive :one
-- The person change guard's lock: FOR UPDATE, the one row lock that conflicts with the KEY
-- SHARE every new membership of the person takes (the foreign key, and the bulk import's
-- lookup), so no company is joined between the guard's re-read and its commit.
SELECT id, email, first_name, last_name,
       is_active, created_at,
       is_globally_suspended, global_suspension_reason, globally_suspended_at,
       created_by_person_id,
       current_sessions
FROM   identity.persons
WHERE  id = $1
FOR UPDATE;

-- name: GetPersonByIDForShare :one
-- The login's session-insert check (fix round 12, item 1): reads the credential
-- under a SHARE lock in the transaction that inserts the new refresh family.
-- FOR SHARE conflicts with the FOR NO KEY UPDATE every password writer takes, so
-- the read waits for a change that is committing and then sees its result; a change
-- that starts afterwards waits for this transaction (which ends right after the
-- family insert) and then revokes the family it finds. Two logins of one person
-- serialise on the success clear's lock, which the same transaction takes first.
-- Lock order: person (no key update, share) -> the NEW family row -> (one device per
-- login, ADR 0068 D15 as amended by ADR 0079) the person's current session in that
-- company, under the lock already held -> each OTHER active family of that login, revoked.
SELECT id, email, first_name, last_name,
       is_active, created_at,
       is_globally_suspended, global_suspension_reason, globally_suspended_at,
       created_by_person_id,
       current_sessions
FROM   identity.persons
WHERE  id = $1
FOR SHARE;

-- name: GetPersonsByIDs :many
-- Batched hydration — single round-trip via `id = ANY(...)` instead of
-- N GetPersonByID calls. Column list mirrors GetPersonByID exactly so
-- it reuses the IdentityPerson model.
SELECT id, email, first_name, last_name,
       is_active, created_at,
       is_globally_suspended, global_suspension_reason, globally_suspended_at,
       created_by_person_id,
       current_sessions
FROM   identity.persons
WHERE  id = ANY(sqlc.arg(ids)::uuid[]);

-- name: GetPersonByEmail :one
SELECT id, email, first_name, last_name,
       is_active, created_at,
       is_globally_suspended, global_suspension_reason, globally_suspended_at,
       created_by_person_id,
       current_sessions
FROM   identity.persons
WHERE  email = $1;

-- name: GetPersonsByEmailsForKeyShare :many
-- The bulk import's lookup of the people a chunk names (plan 2026-12-07): one probe of the
-- unique email index per address, read FOR KEY SHARE, in id order, so a person the import
-- joins keeps their address (an email change is a key update) and stays until the import's
-- transaction ends. KEY SHARE, not SHARE: it does not conflict with the FOR NO KEY UPDATE
-- of sign-in, activation or a credential issue, so a chunk never waits for, or holds up, those
-- writers, and an activation of several of its people in another company cannot deadlock with
-- it. It does conflict with the FOR UPDATE of the person change guard (GetPersonByIDExclusive),
-- as it must: a chunk waits for a guard changing one of its people, and that guard waits for a
-- chunk joining them. No deadlock: the guard takes its tenant locks before any person, holds
-- FOR UPDATE on one (a staff change may hold KEY SHARE on the deciding operator, which the
-- import never waits for), and the import takes its own tenant lock before this read. Same columns as GetPersonByID.
SELECT id, email, first_name, last_name,
       is_active, created_at,
       is_globally_suspended, global_suspension_reason, globally_suspended_at,
       created_by_person_id,
       current_sessions
FROM   identity.persons
WHERE  email = ANY(sqlc.arg(emails)::text[])
ORDER  BY id
FOR KEY SHARE;

-- name: GetPersonAndActiveMembershipsByEmail :many
-- Single-roundtrip auth-routing lookup for the login flow (ADR 0079 amendment, 2026-12-09: a
-- login is a membership's): the Person by email with every CURRENT (active or inactive)
-- membership, its login's credential and its company, one row per membership. LEFT JOIN so a
-- Person without one still surfaces as one row with NULL membership columns, and a membership
-- with no login row as NULL credential columns. Every login branch runs this one query,
-- whatever it finds; the password is checked against each current login that has one.
--
-- Ordered by the company's display name (case-insensitive) then the membership id, the order
-- the company choice lists them in. Roles and permission overrides are read separately, only
-- once the password verified (LoadMembership).
SELECT p.id                              AS person_id,
       p.email,
       p.first_name,
       p.last_name,
       p.is_active,
       p.created_at                      AS person_created_at,
       p.is_globally_suspended,
       p.global_suspension_reason,
       p.globally_suspended_at,
       p.created_by_person_id,
       p.current_sessions,
       m.id                              AS membership_id,
       m.tenant_id,
       m.status                          AS membership_status,
       t.slug                            AS tenant_slug,
       t.display_name                    AS tenant_display_name,
       t.status                          AS tenant_status,
       l.password_hash,
       l.security_stamp,
       l.must_change_password,
       l.temporary_password_expires_at,
       l.password_set_at
FROM   identity.persons p
LEFT   JOIN identity.tenant_memberships m
       ON  m.person_id = p.id AND m.status IN ('active', 'inactive')
LEFT   JOIN identity.tenants t
       ON  t.id = m.tenant_id
LEFT   JOIN identity.membership_logins l
       ON  l.membership_id = m.id
WHERE  p.email = $1
ORDER  BY lower(t.display_name), m.id;

-- name: UpdatePerson :exec
-- General-purpose update covering a staff email change, the profile, global
-- suspension / lift and the sessions (one per company). Repository writes whatever
-- the aggregate currently says.
UPDATE identity.persons
SET    email                            = $2,
       first_name                       = $3,
       last_name                        = $4,
       is_active                        = $5,
       is_globally_suspended            = $6,
       global_suspension_reason         = $7,
       globally_suspended_at            = $8,
       current_sessions                 = $9
WHERE  id = $1;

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
