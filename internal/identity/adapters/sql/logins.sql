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
       l.must_change_password, l.temporary_password_expires_at,
       l.failed_login_count, l.locked_until, l.last_failed_login_at, l.password_set_at
FROM   identity.membership_logins l
JOIN   identity.tenant_memberships m ON m.id = l.membership_id
WHERE  l.membership_id = $1
FOR NO KEY UPDATE OF l;

-- name: GetMembershipLogin :one
SELECT l.membership_id, m.person_id, m.tenant_id, l.password_hash, l.security_stamp,
       l.must_change_password, l.temporary_password_expires_at,
       l.failed_login_count, l.locked_until, l.last_failed_login_at, l.password_set_at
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
       l.must_change_password, l.temporary_password_expires_at,
       l.failed_login_count, l.locked_until, l.last_failed_login_at, l.password_set_at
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
       failed_login_count            = sqlc.arg(failed_login_count),
       locked_until                  = sqlc.narg(locked_until),
       last_failed_login_at          = sqlc.narg(last_failed_login_at),
       password_set_at               = COALESCE(sqlc.narg(password_set_at)::timestamptz, password_set_at),
       updated_at                    = sqlc.arg(now)
WHERE  membership_id = sqlc.arg(membership_id);

-- name: GetSessionGuard :many
-- The per-request session guard (authn, cached by person): the person's current session in
-- each company (one device per login, ADR 0079 amendment fix round 1, I1) with the stamp of the
-- login of their membership there, as one read. One row per session; a person with none is one
-- row with a NULL session. The stamp is NULL when the membership is gone or has no login; a
-- person who may not sign in is answered by is_active / is_globally_suspended. holds_second_factor: the
-- person holds a live (confirmed, unrevoked) second factor (round 2 item 3; uq_mfa_factors_live_person),
-- in the same statement, so the scope gate reads it at no second round trip.
SELECT p.is_active,
       p.is_globally_suspended,
       (s.value #>> '{}')::uuid AS session_id,
       l.security_stamp,
       EXISTS (SELECT 1 FROM identity.mfa_factors f
               WHERE  f.person_id = p.id AND f.revoked_at IS NULL AND f.confirmed_at IS NOT NULL) AS holds_second_factor
FROM   identity.persons p
LEFT   JOIN LATERAL jsonb_each(p.current_sessions) AS s ON true
LEFT   JOIN identity.tenant_memberships m ON m.person_id = p.id AND m.tenant_id = s.key::uuid
LEFT   JOIN identity.membership_logins l ON l.membership_id = m.id
WHERE  p.id = $1;

-- name: AnnounceLoginLocks :many
-- Records, in ONE statement, that the lock each login named was announced, and answers those this
-- call announces, with their owner (what the lock event is written under). A login is announced
-- only while its lock is still the one the attempt set (locked_until = the attempt's, so a lock
-- lifted since, by the attempt's own acceptance or an admin's reset, is never announced) and only
-- once (lock_announced_until differs from it, so a retry announces nothing more): ADR 0079
-- amendment fix round 4, R3-1 / R3-3. The rows are locked FOR NO KEY UPDATE in membership order,
-- as the registration locks them, so a concurrent clear waits for this announcement to commit and
-- the lock event always precedes its unlock event.
WITH want AS (
    SELECT unnest(sqlc.arg(membership_ids)::uuid[])        AS membership_id,
           unnest(sqlc.arg(locked_untils)::timestamptz[]) AS locked_until
), cur AS (
    SELECT t.membership_id
    FROM   identity.membership_logins AS t
    JOIN   want ON want.membership_id = t.membership_id AND want.locked_until = t.locked_until
    WHERE  (t.lock_announced_until IS NULL OR t.lock_announced_until <> t.locked_until)
    ORDER  BY t.membership_id
    FOR NO KEY UPDATE OF t
), marked AS (
    UPDATE identity.membership_logins l
    SET    lock_announced_until = l.locked_until
    FROM   cur
    WHERE  l.membership_id = cur.membership_id
    RETURNING l.membership_id
)
SELECT marked.membership_id, m.person_id, m.tenant_id
FROM   marked
JOIN   identity.tenant_memberships m ON m.id = marked.membership_id
ORDER  BY marked.membership_id;

-- name: RegisterLoginFailedLogins :many
-- ONE atomic statement counts a failed attempt against each login named (ADR 0068 D12, per
-- login since the ADR 0079 amendment fix round 1, C1: a wrong password counts against each
-- current login it was tried on). The rows are locked FOR NO KEY UPDATE in membership order (so
-- two attempts of one email never deadlock), the new count and lock are computed from the
-- locked version, and the caller decides "locked" per login from the RETURNING rows.
--
-- Mirrors login.RegisterFailedLogin exactly (a parity test pins it): the window resets the
-- count to 1 when the previous failure is OLDER than window_secs; a lock still in force is
-- kept; otherwise reaching max_failed locks for lock_secs; an expired lock is cleared only when
-- the window has elapsed. prev_locked_until tells the login this attempt actually locked (its
-- lock event is written once the attempt's outcome is known, fix round 3, N4); person_id and
-- tenant_id are its owner.
-- Each named login is locked by one probe of its key (a LATERAL per id, the ids sorted and distinct,
-- so the locks are taken in membership order): as `membership_id = ANY($ids) ORDER BY membership_id
-- FOR NO KEY UPDATE` the plans read the key as a bitmap of the list and sorted it (lane ST).
UPDATE identity.membership_logins l
SET    failed_login_count   = c.cnt,
       last_failed_login_at = sqlc.arg(now)::timestamptz,
       locked_until         = CASE
           WHEN c.prev_locked > sqlc.arg(now)::timestamptz THEN c.prev_locked
           WHEN c.cnt >= sqlc.arg(max_failed)::int         THEN sqlc.arg(now)::timestamptz + (sqlc.arg(lock_secs)::float8 * interval '1 second')
           WHEN c.elapsed                                   THEN NULL
           ELSE c.prev_locked
       END
FROM (
    SELECT s.membership_id, s.prev_locked, s.elapsed, s.cur_count AS prev_count, s.prev_last,
           CASE WHEN s.elapsed THEN 1 ELSE s.cur_count + 1 END AS cnt
    FROM (
        SELECT cur.membership_id,
               cur.locked_until       AS prev_locked,
               cur.failed_login_count AS cur_count,
               cur.last_failed_login_at AS prev_last,
               (cur.last_failed_login_at IS NOT NULL
                AND cur.last_failed_login_at < sqlc.arg(now)::timestamptz - (sqlc.arg(window_secs)::float8 * interval '1 second')) AS elapsed
        FROM   (SELECT DISTINCT unnest(sqlc.arg(membership_ids)::uuid[]) AS id ORDER BY id) k
        CROSS  JOIN LATERAL (SELECT y.membership_id, y.locked_until, y.failed_login_count, y.last_failed_login_at
                             FROM   identity.membership_logins y
                             WHERE  y.membership_id = k.id
                             FOR    NO KEY UPDATE) cur
        ORDER  BY k.id
    ) s
) c
JOIN   identity.tenant_memberships m ON m.id = c.membership_id
WHERE  l.membership_id = c.membership_id
RETURNING l.membership_id, m.person_id, m.tenant_id, l.failed_login_count, l.locked_until,
          c.prev_locked AS prev_locked_until, c.prev_count AS prev_failed_count, c.prev_last AS prev_last_failed_at;

-- name: RevertLoginFailedLogin :one
-- Undoes the count one attempt registered at sqlc.arg(at) on a login, because another login of the
-- person accepted the password (ADR 0079 amendment fix round 2: an attempt counts as a failure only
-- when no current login accepts it). Mirrors login.RevertFailedLogin (a parity test pins it): when
-- the row is still what the attempt wrote (its count, its time) it goes back to the row the attempt
-- found; when a later failure counted since, only this attempt's one comes off (never below zero).
-- A lock this attempt set itself (own_lock, NULL for every other attempt) is lifted back to the
-- lock before it, announcing nothing: the lock was never announced (fix round 3, N4: an attempt's
-- events are its net effect); anyone else's lock stays. No row: the membership has no login.
WITH cur AS (
    SELECT t.membership_id, t.failed_login_count, t.last_failed_login_at, t.locked_until
    FROM   identity.membership_logins AS t
    WHERE  t.membership_id = sqlc.arg(membership_id)
    FOR NO KEY UPDATE OF t
), unchanged AS (
    SELECT cur.membership_id,
           (cur.failed_login_count = sqlc.arg(registered_count)::int
            AND cur.last_failed_login_at = sqlc.arg(at)::timestamptz) AS same,
           COALESCE(cur.locked_until = sqlc.narg(own_lock)::timestamptz, false) AS own
    FROM   cur
), reverted AS (
    UPDATE identity.membership_logins l
    SET    failed_login_count   = CASE WHEN u.same THEN sqlc.arg(prev_count)::int ELSE GREATEST(cur.failed_login_count - 1, 0) END,
           last_failed_login_at = CASE WHEN u.same THEN sqlc.narg(prev_last_failed)::timestamptz ELSE cur.last_failed_login_at END,
           locked_until         = CASE WHEN u.own THEN sqlc.narg(prev_locked)::timestamptz ELSE cur.locked_until END
    FROM   cur JOIN unchanged u ON u.membership_id = cur.membership_id
    WHERE  l.membership_id = cur.membership_id
    RETURNING l.membership_id
)
SELECT EXISTS (SELECT 1 FROM reverted) AS reverted
FROM   unchanged u;

-- name: RegisterLoginSuccessfulLogin :one
-- The login's success clear (per login since fix round 1, C1): its attempt was registered
-- BEFORE the verify (RegisterLoginFailedLogins), so a correct password undoes that count, and
-- it must never undo a LOCK set by anyone else: the row is locked, and the counter is cleared
-- only when no lock is in force at now, or the lock in force is own_lock, the one this very
-- attempt's registration set when it crossed the threshold (NULL for every other attempt), so
-- nine wrong passwords plus the right one still sign in while a right password arriving after
-- SOMEONE ELSE's lock never does. Zero cleared = a concurrent failure locked the login while this
-- attempt was being verified. Returns what the row held before the clear, and its owner.
WITH cur AS (
    SELECT t.membership_id, t.failed_login_count, t.locked_until
    FROM   identity.membership_logins AS t
    WHERE  t.membership_id = sqlc.arg(membership_id)
    FOR NO KEY UPDATE OF t
), cleared AS (
    UPDATE identity.membership_logins l
    SET    failed_login_count   = 0,
           locked_until         = NULL,
           last_failed_login_at = NULL
    FROM   cur
    WHERE  l.membership_id = cur.membership_id
      AND  (cur.locked_until IS NULL
            OR cur.locked_until <= sqlc.arg(now)::timestamptz
            OR cur.locked_until = sqlc.narg(own_lock)::timestamptz)
    RETURNING l.membership_id
)
SELECT cur.failed_login_count AS prev_failed_count,
       cur.locked_until       AS prev_locked_until,
       EXISTS (SELECT 1 FROM cleared) AS cleared,
       m.person_id,
       m.tenant_id
FROM   cur
JOIN   identity.tenant_memberships m ON m.id = cur.membership_id;
