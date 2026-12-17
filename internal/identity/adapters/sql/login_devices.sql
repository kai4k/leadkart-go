-- Known browsers' failed-password counters — identity.login_device_failures (ADR 0079 amendment, the
-- known browser; OWASP device cookie). One row per (login, browser); the same rule and the same
-- statement shapes as the login's own counter in logins.sql (login.Counter; a parity test pins each
-- statement to it). Not RLS-scoped, like identity.membership_logins: the anonymous sign-in uses it.

-- name: EnsureLoginDeviceRows :exec
-- A browser's rows for the logins named, written only when there is none, in membership order (two
-- first attempts race on the primary key; the second inserts nothing and RegisterLoginDeviceFailures
-- then waits on the row lock). A zero row counts nothing: RegisterLoginDeviceFailures counts in the
-- same transaction. A login with no row has no browser rows (its attempt has no outcome either).
INSERT INTO identity.login_device_failures (membership_id, device_key)
SELECT k.id, sqlc.arg(device_key)::bytea
FROM   (SELECT DISTINCT unnest(sqlc.arg(membership_ids)::uuid[]) AS id) k
JOIN   identity.membership_logins l ON l.membership_id = k.id
ORDER  BY k.id
ON CONFLICT (membership_id, device_key) DO NOTHING;

-- name: RegisterLoginDeviceFailures :many
-- ONE atomic statement counts a failed attempt of the browser against each login named, as
-- RegisterLoginFailedLogins does on the login's own rows: the rows locked FOR NO KEY UPDATE in
-- membership order, the new count and lock computed from the locked version, the caller deciding
-- "locked" per login from the RETURNING rows. Mirrors login.Counter.Register exactly.
UPDATE identity.login_device_failures d
SET    failed_count   = c.cnt,
       last_failed_at = sqlc.arg(now)::timestamptz,
       locked_until   = CASE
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
               cur.locked_until   AS prev_locked,
               cur.failed_count   AS cur_count,
               cur.last_failed_at AS prev_last,
               (cur.last_failed_at IS NOT NULL
                AND cur.last_failed_at < sqlc.arg(now)::timestamptz - (sqlc.arg(window_secs)::float8 * interval '1 second')) AS elapsed
        FROM   (SELECT DISTINCT unnest(sqlc.arg(membership_ids)::uuid[]) AS id ORDER BY id) k
        CROSS  JOIN LATERAL (SELECT y.membership_id, y.locked_until, y.failed_count, y.last_failed_at
                             FROM   identity.login_device_failures y
                             WHERE  y.membership_id = k.id AND y.device_key = sqlc.arg(device_key)::bytea
                             FOR    NO KEY UPDATE) cur
        ORDER  BY k.id
    ) s
) c
WHERE  d.membership_id = c.membership_id AND d.device_key = sqlc.arg(device_key)::bytea
RETURNING d.membership_id, d.failed_count, d.locked_until,
          c.prev_locked AS prev_locked_until, c.prev_count AS prev_failed_count, c.prev_last AS prev_last_failed_at;

-- name: RevertLoginDeviceFailure :one
-- Undoes the count one attempt of the browser registered at sqlc.arg(at) on a login, as
-- RevertLoginFailedLogin does on the login's own row (login.Counter.Revert). No row: nothing to undo.
WITH cur AS (
    SELECT t.membership_id, t.failed_count, t.last_failed_at, t.locked_until
    FROM   identity.login_device_failures AS t
    WHERE  t.membership_id = sqlc.arg(membership_id) AND t.device_key = sqlc.arg(device_key)::bytea
    FOR NO KEY UPDATE OF t
), unchanged AS (
    SELECT cur.membership_id,
           (cur.failed_count = sqlc.arg(registered_count)::int
            AND cur.last_failed_at = sqlc.arg(at)::timestamptz) AS same,
           COALESCE(cur.locked_until = sqlc.narg(own_lock)::timestamptz, false) AS own
    FROM   cur
), reverted AS (
    UPDATE identity.login_device_failures l
    SET    failed_count   = CASE WHEN u.same THEN sqlc.arg(prev_count)::int ELSE GREATEST(cur.failed_count - 1, 0) END,
           last_failed_at = CASE WHEN u.same THEN sqlc.narg(prev_last_failed)::timestamptz ELSE cur.last_failed_at END,
           locked_until   = CASE WHEN u.own THEN sqlc.narg(prev_locked)::timestamptz ELSE cur.locked_until END
    FROM   cur JOIN unchanged u ON u.membership_id = cur.membership_id
    WHERE  l.membership_id = cur.membership_id AND l.device_key = sqlc.arg(device_key)::bytea
    RETURNING l.membership_id
)
SELECT EXISTS (SELECT 1 FROM reverted) AS reverted
FROM   unchanged u;

-- name: RegisterLoginDeviceSuccess :one
-- The browser's success clear on a login, as RegisterLoginSuccessfulLogin does on the login's own row:
-- cleared only when no lock is in force at now or the lock in force is own_lock. No row: nothing to clear.
WITH cur AS (
    SELECT t.membership_id, t.failed_count, t.locked_until
    FROM   identity.login_device_failures AS t
    WHERE  t.membership_id = sqlc.arg(membership_id) AND t.device_key = sqlc.arg(device_key)::bytea
    FOR NO KEY UPDATE OF t
), cleared AS (
    UPDATE identity.login_device_failures l
    SET    failed_count   = 0,
           locked_until   = NULL,
           last_failed_at = NULL
    FROM   cur
    WHERE  l.membership_id = cur.membership_id AND l.device_key = sqlc.arg(device_key)::bytea
      AND  (cur.locked_until IS NULL
            OR cur.locked_until <= sqlc.arg(now)::timestamptz
            OR cur.locked_until = sqlc.narg(own_lock)::timestamptz)
    RETURNING l.membership_id
)
SELECT cur.failed_count AS prev_failed_count,
       cur.locked_until AS prev_locked_until,
       EXISTS (SELECT 1 FROM cleared) AS cleared
FROM   cur;

-- name: ClearLoginDeviceFailures :exec
-- The company's admin reset of one login: every browser's counter of that login goes, no other
-- login's (the primary key's leading column serves the lookup).
DELETE FROM identity.login_device_failures WHERE membership_id = sqlc.arg(membership_id);

-- name: PurgeLoginDeviceFailures :execrows
-- Deletes a bounded batch of rows whose window AND lock have both passed (a cleared row has no
-- failure at all). sqlc.arg(window_cutoff) is now minus the lockout window; sqlc.arg(now) ends any lock.
DELETE FROM identity.login_device_failures
WHERE (membership_id, device_key) IN (
    SELECT t.membership_id, t.device_key
    FROM   identity.login_device_failures t
    WHERE  (t.last_failed_at IS NULL OR t.last_failed_at < sqlc.arg(window_cutoff)::timestamptz)
      AND  (t.locked_until IS NULL OR t.locked_until <= sqlc.arg(now)::timestamptz)
    ORDER  BY t.last_failed_at NULLS FIRST
    LIMIT  sqlc.arg(batch_size)::int
    FOR UPDATE SKIP LOCKED
);
