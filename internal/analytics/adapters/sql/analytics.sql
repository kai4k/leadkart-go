-- name: InsertFact :exec
-- The key is the source record's identity, so a redelivered or replayed event adds nothing.
INSERT INTO analytics.facts (tenant_id, kind, key, at, member_id, ref_id, party_id, amount, detail)
VALUES (sqlc.arg('tenant_id'), sqlc.arg('kind'), sqlc.arg('key'), sqlc.arg('at'), sqlc.narg('member_id'),
        sqlc.narg('ref_id'), sqlc.narg('party_id'), sqlc.arg('amount'), sqlc.arg('detail'))
ON CONFLICT (tenant_id, kind, key) DO NOTHING;

-- name: LoadFacts :many
-- The window's facts, and the facts of any date that share a record or a party with one of them and
-- that activity.Tally looks up: who booked the order behind a receipt, who held the lead behind it.
-- The kind list is Tally's index() and invoice(); any other kind outside the window counts nothing.
-- shortcut: folded at read over the raw facts; add a rolled-up table when reads get slow.
WITH subjects AS (
    SELECT w.ref_id AS id FROM analytics.facts w
    WHERE  w.tenant_id = sqlc.arg('tenant_id') AND w.at >= sqlc.arg('from_at') AND w.at < sqlc.arg('to_at') AND w.ref_id IS NOT NULL
    UNION
    SELECT w.party_id FROM analytics.facts w
    WHERE  w.tenant_id = sqlc.arg('tenant_id') AND w.at >= sqlc.arg('from_at') AND w.at < sqlc.arg('to_at') AND w.party_id IS NOT NULL
)
SELECT f.kind, f.key, f.at, f.member_id, f.ref_id, f.party_id, f.amount, f.detail
FROM   analytics.facts f
WHERE  f.tenant_id = sqlc.arg('tenant_id') AND f.at >= sqlc.arg('from_at') AND f.at < sqlc.arg('to_at')
UNION
SELECT f.kind, f.key, f.at, f.member_id, f.ref_id, f.party_id, f.amount, f.detail
FROM   analytics.facts f
JOIN   subjects s ON f.ref_id = s.id
WHERE  f.tenant_id = sqlc.arg('tenant_id')
  AND  f.kind IN ('reminder_created', 'reminder_reassigned', 'reminder_rescheduled', 'reminder_done',
                  'reminder_cancelled', 'order_booked', 'order_reopened', 'order_cancelled',
                  'receipt_cancelled', 'lead_assigned', 'cheque_paid', 'invoice')
UNION
SELECT f.kind, f.key, f.at, f.member_id, f.ref_id, f.party_id, f.amount, f.detail
FROM   analytics.facts f
JOIN   subjects s ON f.party_id = s.id
WHERE  f.tenant_id = sqlc.arg('tenant_id')
  AND  f.kind IN ('reminder_created', 'reminder_reassigned', 'reminder_rescheduled', 'reminder_done',
                  'reminder_cancelled', 'order_booked', 'order_reopened', 'order_cancelled',
                  'receipt_cancelled', 'lead_assigned', 'cheque_paid', 'invoice');

-- name: EarliestFactAt :one
SELECT min(at)::timestamptz AS at FROM analytics.facts WHERE tenant_id = sqlc.arg('tenant_id');

-- name: ListActivityTargets :many
SELECT membership_id, period, targets, version, updated_by_membership_id, updated_at
FROM   analytics.activity_targets
WHERE  tenant_id = sqlc.arg('tenant_id') AND period = ANY(sqlc.arg('periods')::text[]);

-- name: LockActivityTargets :many
SELECT membership_id, period, targets, version, updated_by_membership_id, updated_at
FROM   analytics.activity_targets
WHERE  tenant_id = sqlc.arg('tenant_id') AND period = sqlc.arg('period')
AND    membership_id = ANY(sqlc.arg('member_ids')::uuid[])
ORDER  BY membership_id
FOR UPDATE;

-- name: InsertActivityTarget :execrows
-- A lost first-save race inserts nothing, which the repository answers as a stale version.
INSERT INTO analytics.activity_targets
    (tenant_id, membership_id, period, targets, version, created_by_membership_id, updated_by_membership_id, updated_at)
VALUES (sqlc.arg('tenant_id'), sqlc.arg('membership_id'), sqlc.arg('period'), sqlc.arg('targets'), sqlc.arg('version'),
        sqlc.narg('updated_by'), sqlc.narg('updated_by'), sqlc.arg('updated_at'))
ON CONFLICT (tenant_id, membership_id, period) DO NOTHING;

-- name: UpdateActivityTarget :exec
UPDATE analytics.activity_targets
SET    targets = sqlc.arg('targets'), version = sqlc.arg('version'),
       updated_by_membership_id = sqlc.narg('updated_by'), updated_at = sqlc.arg('updated_at')
WHERE  tenant_id = sqlc.arg('tenant_id') AND membership_id = sqlc.arg('membership_id') AND period = sqlc.arg('period');

-- name: CountOpenOverdueReminders :many
-- The reminder's holder is the latest reassignment's, its due date the latest reschedule's.
WITH open AS (
    SELECT COALESCE((SELECT a.member_id FROM analytics.facts a
                     WHERE a.tenant_id = c.tenant_id AND a.ref_id = c.ref_id AND a.kind = 'reminder_reassigned'
                     ORDER BY a.at DESC LIMIT 1), c.member_id)::uuid AS member,
           COALESCE((SELECT s.at FROM analytics.facts s
                     WHERE s.tenant_id = c.tenant_id AND s.ref_id = c.ref_id AND s.kind = 'reminder_rescheduled'
                     ORDER BY s.amount DESC LIMIT 1), c.at)::timestamptz AS due
    FROM   analytics.facts c
    WHERE  c.tenant_id = sqlc.arg('tenant_id') AND c.kind = 'reminder_created'
    AND    NOT EXISTS (SELECT 1 FROM analytics.facts x
                       WHERE x.tenant_id = c.tenant_id AND x.ref_id = c.ref_id
                       AND   x.kind IN ('reminder_done', 'reminder_cancelled'))
)
SELECT open.member::uuid AS member_id, count(*)::bigint AS n
FROM   open
WHERE  open.due < sqlc.arg('as_of')::timestamptz AND open.member = ANY(sqlc.arg('member_ids')::uuid[])
GROUP  BY open.member;
