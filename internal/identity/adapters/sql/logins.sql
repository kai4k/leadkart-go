-- Login queries — identity.membership_logins (ADR 0079 amendment, 2026-12-09): the login of one
-- membership (company + email). Not RLS-scoped (like identity.persons, which held the credential
-- before): the anonymous sign-in reads it across tenants. Every read joins the membership for
-- its owner (person, tenant) as it is NOW: a membership moved to another person (an email change)
-- takes its login with it.

-- name: InsertMembershipLoginIfMissing :exec
-- The first write of a membership's login: a row with no password and a fresh stamp, written
-- only when there is none (two first writers race on the primary key; the second inserts
-- nothing and then waits on the row lock of GetMembershipLoginForUpdate).
INSERT INTO identity.membership_logins (membership_id, security_stamp, updated_at)
SELECT m.id, sqlc.arg(security_stamp)::uuid, sqlc.arg(now)::timestamptz
FROM   identity.tenant_memberships m
WHERE  m.id = sqlc.arg(membership_id)::uuid
ON CONFLICT (membership_id) DO NOTHING;

-- name: GetMembershipLoginForUpdate :one
-- The aggregate-writer load (UpdateByID): the login row locked FOR NO KEY UPDATE, so every
-- credential writer of one membership serialises on it; the membership row is only read (its
-- owner now), never locked here. Lock order of every credential change: tenant authority lock,
-- membership, person, then this row.
SELECT l.membership_id, m.person_id, m.tenant_id, l.password_hash, l.security_stamp,
       l.must_change_password, l.temporary_password_expires_at
FROM   identity.membership_logins l
JOIN   identity.tenant_memberships m ON m.id = l.membership_id
WHERE  l.membership_id = $1
FOR NO KEY UPDATE OF l;

-- name: GetMembershipLogin :one
SELECT l.membership_id, m.person_id, m.tenant_id, l.password_hash, l.security_stamp,
       l.must_change_password, l.temporary_password_expires_at
FROM   identity.membership_logins l
JOIN   identity.tenant_memberships m ON m.id = l.membership_id
WHERE  l.membership_id = $1;

-- name: GetMembershipLoginForShare :one
-- The session step's re-check (fix round 12, item 1, per login since the ADR 0079 amendment):
-- reads the credential under a SHARE lock in the transaction that inserts the new refresh
-- family, so a credential writer that is committing is waited for and one that starts later
-- waits for this transaction and then revokes the family it finds. Lock order: person (no key
-- update, share) -> this login (share) -> the NEW family row.
SELECT l.membership_id, m.person_id, m.tenant_id, l.password_hash, l.security_stamp,
       l.must_change_password, l.temporary_password_expires_at
FROM   identity.membership_logins l
JOIN   identity.tenant_memberships m ON m.id = l.membership_id
WHERE  l.membership_id = $1
FOR SHARE OF l;

-- name: UpdateMembershipLogin :exec
UPDATE identity.membership_logins
SET    password_hash                 = sqlc.narg(password_hash),
       security_stamp                = sqlc.arg(security_stamp),
       must_change_password          = sqlc.arg(must_change_password),
       temporary_password_expires_at = sqlc.narg(temporary_password_expires_at),
       updated_at                    = sqlc.arg(now)
WHERE  membership_id = sqlc.arg(membership_id);

-- name: GetSessionGuard :one
-- The per-request session guard (authn, cached by person): the person's one current session, and
-- the stamp of the login of the membership that session is in (the family's company), as one
-- read. The stamp is NULL when the session's membership has no login or the person has no
-- session; a person who may not sign in is answered by is_active / is_globally_suspended.
SELECT p.current_session_id,
       p.is_active,
       p.is_globally_suspended,
       l.security_stamp
FROM   identity.persons p
LEFT   JOIN identity.refresh_token_families f ON f.id = p.current_session_id
LEFT   JOIN identity.tenant_memberships m ON m.person_id = p.id AND m.tenant_id = f.tenant_id
LEFT   JOIN identity.membership_logins l ON l.membership_id = m.id
WHERE  p.id = $1;
