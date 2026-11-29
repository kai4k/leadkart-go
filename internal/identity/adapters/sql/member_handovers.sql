-- Leaver handovers (ADR 0077): identity.member_handovers and identity.member_handover_results.

-- name: InsertMemberHandover :exec
-- Written once, in the transaction of the deactivation that carried the plan.
INSERT INTO identity.member_handovers (
    id, tenant_id, membership_id, requested_by_membership_id, reason, work_to,
    work_target_membership_id, reports_to_membership_id, reports_moved, reports_skipped,
    requests_cancelled, created_at
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12);

-- name: GetLatestMemberHandover :many
-- A leaver's latest handover (zero or one row); idx_member_handovers_member.
SELECT id, tenant_id, membership_id, requested_by_membership_id, reason, work_to,
       work_target_membership_id, reports_to_membership_id, reports_moved, reports_skipped,
       requests_cancelled, created_at
FROM   identity.member_handovers
WHERE  tenant_id = sqlc.arg(tenant_id)::uuid
  AND  membership_id = sqlc.arg(membership_id)::uuid
ORDER  BY created_at DESC, id DESC
LIMIT  1;

-- name: InsertMemberHandoverResult :exec
-- One row per kind; a redelivered event hits the primary key and is dropped.
INSERT INTO identity.member_handover_results (
    handover_id, tenant_id, kind, target_membership_id, chosen, assigned, remaining, created_at
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
ON CONFLICT (handover_id, kind) DO NOTHING;

-- name: ListMemberHandoverResults :many
SELECT handover_id, tenant_id, kind, target_membership_id, chosen, assigned, remaining, created_at
FROM   identity.member_handover_results
WHERE  tenant_id = sqlc.arg(tenant_id)::uuid
  AND  handover_id = sqlc.arg(handover_id)::uuid
ORDER  BY kind;
