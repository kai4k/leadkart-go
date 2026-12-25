-- name: InsertFact :exec
-- The key is the source record's identity, so a redelivered or replayed event adds nothing.
INSERT INTO analytics.facts (tenant_id, kind, key, at, member_id, ref_id, party_id, amount, detail)
VALUES (sqlc.arg('tenant_id'), sqlc.arg('kind'), sqlc.arg('key'), sqlc.arg('at'), sqlc.narg('member_id'),
        sqlc.narg('ref_id'), sqlc.narg('party_id'), sqlc.arg('amount'), sqlc.arg('detail'))
ON CONFLICT (tenant_id, kind, key) DO NOTHING;

-- name: LoadFacts :many
-- The window's facts, and every fact of any date that shares a record or a party with one of them:
-- who booked the order behind a receipt, who held the lead behind a quotation.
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
UNION
SELECT f.kind, f.key, f.at, f.member_id, f.ref_id, f.party_id, f.amount, f.detail
FROM   analytics.facts f
JOIN   subjects s ON f.party_id = s.id
WHERE  f.tenant_id = sqlc.arg('tenant_id');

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
