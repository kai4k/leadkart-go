-- Purchase module — credit applications (migration 20261215000001; apply-credit spec 2026-12-14): a supplier's
-- credit set against what is owed, one row per application or reversal. Append-only: the application role may
-- only SELECT and INSERT (20261215000002); an application is undone by its reversal, a row naming it
-- (reverses_id, unique per company). RLS scopes every read to the company; the reads key on tenant_id too.

-- name: InsertCreditApplications :exec
-- One write's entries in ONE statement (a multi-row INSERT ... SELECT FROM unnest, as the opening payables). The
-- arrays are parallel, one element per entry; a NULL element of reverses_ids is an application, and exactly one of
-- created_bys and operator_person_ids is set per entry (the author CHECK).
INSERT INTO purchase.credit_applications (
    id, tenant_id, party_id, source_kind, source_id, target_kind, target_id, amount_paise, reverses_id, reason,
    applied_on, created_at, created_by_membership_id, operator_person_id
)
SELECT u.id, sqlc.arg('tenant_id')::uuid, u.party_id, u.source_kind, u.source_id, u.target_kind, u.target_id, u.amount_paise,
       u.reverses_id, u.reason, u.applied_on, u.created_at, u.created_by, u.operator_person_id
FROM   (SELECT unnest(sqlc.arg('ids')::uuid[])                  AS id,
               unnest(sqlc.arg('party_ids')::uuid[])            AS party_id,
               unnest(sqlc.arg('source_kinds')::text[])         AS source_kind,
               unnest(sqlc.arg('source_ids')::uuid[])           AS source_id,
               unnest(sqlc.arg('target_kinds')::text[])         AS target_kind,
               unnest(sqlc.arg('target_ids')::uuid[])           AS target_id,
               unnest(sqlc.arg('amounts_paise')::bigint[])      AS amount_paise,
               unnest(sqlc.arg('reverses_ids')::uuid[])         AS reverses_id,
               unnest(sqlc.arg('reasons')::text[])              AS reason,
               unnest(sqlc.arg('applied_ons')::date[])          AS applied_on,
               unnest(sqlc.arg('created_ats')::timestamptz[])   AS created_at,
               unnest(sqlc.arg('created_bys')::uuid[])          AS created_by,
               unnest(sqlc.arg('operator_person_ids')::uuid[])  AS operator_person_id) AS u;

-- name: GetCreditApplication :one
-- One entry by its key, with the id of the entry reversing it (NULL while it stands), found through
-- uq_purchase_credit_applications_reverses.
SELECT a.id, a.tenant_id, a.party_id, a.source_kind, a.source_id, a.target_kind, a.target_id, a.amount_paise, a.reverses_id,
       a.reason, a.applied_on, a.created_at, a.created_by_membership_id, a.operator_person_id, r.id AS reversed_by_id
FROM   purchase.credit_applications a
LEFT   JOIN purchase.credit_applications r ON r.tenant_id = a.tenant_id AND r.reverses_id = a.id
WHERE  a.tenant_id = sqlc.arg('tenant_id')
AND    a.id        = sqlc.arg('id');

-- name: ListLiveCreditApplicationsBySource :many
-- A source's applications that stand: neither a reversal nor reversed, in id order (UUIDv7: the order they were
-- written). The source's entries come through idx_purchase_credit_apps_source; each is probed for its reversal
-- through uq_purchase_credit_applications_reverses.
SELECT a.id, a.tenant_id, a.party_id, a.source_kind, a.source_id, a.target_kind, a.target_id, a.amount_paise, a.reverses_id,
       a.reason, a.applied_on, a.created_at, a.created_by_membership_id, a.operator_person_id
FROM   purchase.credit_applications a
WHERE  a.tenant_id   = sqlc.arg('tenant_id')
AND    a.source_id   = sqlc.arg('source_id')
AND    a.reverses_id IS NULL
AND    NOT EXISTS (SELECT 1 FROM purchase.credit_applications r WHERE r.tenant_id = a.tenant_id AND r.reverses_id = a.id)
ORDER  BY a.id;
