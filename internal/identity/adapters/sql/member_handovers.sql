-- Leaver handovers (ADR 0077): identity.member_handovers, identity.member_handover_results and
-- identity.member_handover_retries.

-- name: InsertMemberHandover :exec
-- Written once, in the transaction of the deactivation that carried the plan.
INSERT INTO identity.member_handovers (
    id, tenant_id, membership_id, created_by_membership_id, reason, work_to,
    work_target_membership_id, reports_to_membership_id, reports_moved, reports_skipped,
    requests_cancelled, created_at, lead_membership_id, moved_report_ids, requests_waiting, act_operator_id, plan,
    requests_waiting_moved
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18);

-- name: GetLatestMemberHandover :many
-- A leaver's latest handover (zero or one row), idx_member_handovers_member, with when it was last
-- retried (idx_member_handover_retries_handover; NULL: never).
SELECT h.id, h.tenant_id, h.membership_id, h.created_by_membership_id, h.reason, h.work_to,
       h.work_target_membership_id, h.reports_to_membership_id, h.reports_moved, h.reports_skipped,
       h.requests_cancelled, h.created_at, h.lead_membership_id, h.moved_report_ids, h.requests_waiting, h.act_operator_id, h.plan,
       h.requests_waiting_moved,
       (SELECT r.created_at FROM identity.member_handover_retries r
        WHERE  r.tenant_id = h.tenant_id AND r.handover_id = h.id
        ORDER  BY r.created_at DESC LIMIT 1)::timestamptz AS last_retry_at
FROM   identity.member_handovers h
WHERE  h.tenant_id = sqlc.arg('tenant_id')::uuid
  AND  h.membership_id = sqlc.arg('membership_id')::uuid
ORDER  BY h.created_at DESC, h.id DESC
LIMIT  1;

-- name: ListLatestMemberHandovers :many
-- The latest handover of each of a page of members, in one read (the member list's "Work waiting" flag):
-- the (tenant_id, membership_id, created_at DESC, id DESC) index walks each listed member's handovers
-- newest first and DISTINCT ON keeps the first of each. One row per member that has a handover, with
-- when it was last retried (idx_member_handover_retries_handover).
SELECT DISTINCT ON (h.membership_id)
       h.id, h.tenant_id, h.membership_id, h.created_by_membership_id, h.reason, h.work_to,
       h.work_target_membership_id, h.reports_to_membership_id, h.reports_moved, h.reports_skipped,
       h.requests_cancelled, h.created_at, h.lead_membership_id, h.moved_report_ids, h.requests_waiting, h.act_operator_id, h.plan,
       h.requests_waiting_moved,
       (SELECT r.created_at FROM identity.member_handover_retries r
        WHERE  r.tenant_id = h.tenant_id AND r.handover_id = h.id
        ORDER  BY r.created_at DESC LIMIT 1)::timestamptz AS last_retry_at
FROM   identity.member_handovers h
WHERE  h.tenant_id = sqlc.arg('tenant_id')::uuid
  AND  h.membership_id = ANY(sqlc.arg('membership_ids')::uuid[])
ORDER  BY h.membership_id, h.created_at DESC, h.id DESC;

-- name: ListMemberHandoverResultsOf :many
-- The results of several handovers in one read (primary key (handover_id, kind)).
SELECT handover_id, tenant_id, kind, target_membership_id, chosen, assigned, remaining, created_at
FROM   identity.member_handover_results
WHERE  tenant_id = sqlc.arg('tenant_id')::uuid
  AND  handover_id = ANY(sqlc.arg('handover_ids')::uuid[])
ORDER  BY handover_id, kind;

-- name: LockMemberHandover :exec
-- LVR-I3: the results of one handover are stored one at a time. The CRM and Tasks results arrive on two
-- topics and are handled concurrently; each transaction stores its row and then reads whether every kind
-- has reported. Under READ COMMITTED each would see only its own uncommitted row, so neither would emit
-- the completion. This transaction-scoped advisory lock (the handover row is insert-only: no UPDATE
-- policy to take a row lock with) makes the second wait for the first to commit; its read then sees both.
-- A retry takes it too, so two admins retrying at once send the plan once.
SELECT pg_advisory_xact_lock(hashtextextended('identity.member_handover:' || sqlc.arg('handover_id')::uuid::text, 0));

-- name: InsertMemberHandoverResult :execrows
-- One row per kind, authored as the handover it answers; a redelivered event hits the primary key
-- and is dropped, and a result for a handover that does not exist writes nothing. The rows written
-- say whether this call stored the result (1) or found it already there (0).
INSERT INTO identity.member_handover_results (
    handover_id, tenant_id, kind, target_membership_id, chosen, assigned, remaining,
    created_by_membership_id, created_at
)
SELECT h.id, h.tenant_id, sqlc.arg(kind)::text, sqlc.narg(target_membership_id)::uuid, sqlc.arg(chosen)::text,
       sqlc.arg(assigned)::integer, sqlc.arg(remaining)::integer, h.created_by_membership_id, sqlc.arg(created_at)::timestamptz
FROM   identity.member_handovers h
WHERE  h.id = sqlc.arg(handover_id)::uuid
  AND  h.tenant_id = sqlc.arg(tenant_id)::uuid
ON CONFLICT (handover_id, kind) DO NOTHING;

-- name: ListMemberHandoverResults :many
-- One handover's results (the leaver's detail page, the completion check): its primary key.
SELECT handover_id, tenant_id, kind, target_membership_id, chosen, assigned, remaining, created_at
FROM   identity.member_handover_results
WHERE  tenant_id = sqlc.arg('tenant_id')::uuid
  AND  handover_id = sqlc.arg('handover_id')::uuid
ORDER  BY kind;

-- name: InsertMemberHandoverRetry :exec
-- LVR-I4: one retry of a hand-over that needed attention, written once: who asked (the admin, or the
-- operator for platform staff: exactly one, by CHECK) and when (the status bound restarts from it).
INSERT INTO identity.member_handover_retries (id, handover_id, tenant_id, created_by_membership_id, act_operator_id, created_at)
VALUES (sqlc.arg('id')::uuid, sqlc.arg('handover_id')::uuid, sqlc.arg('tenant_id')::uuid,
        sqlc.narg('created_by_membership_id')::uuid, sqlc.narg('act_operator_id')::uuid, sqlc.arg('created_at')::timestamptz);
