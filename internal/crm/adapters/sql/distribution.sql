-- Distribution rules (marketplace 2.11): a company's rules, the pick log that makes routing happen once per lead, and the reads the
-- routing and the first-call reminder decide on.

-- name: GetDistributionRules :one
SELECT tenant_id, rules, cap_open_leads, fallback_membership_id, first_call_hours, version, updated_at, updated_by_membership_id
FROM   crm.distribution_rules
WHERE  tenant_id = sqlc.arg(tenant_id)::uuid;

-- name: LockDistributionRules :one
-- The rules under the company's row lock: routing advances a rotation, one lead at a time.
SELECT tenant_id, rules, cap_open_leads, fallback_membership_id, first_call_hours, version, updated_at, updated_by_membership_id
FROM   crm.distribution_rules
WHERE  tenant_id = sqlc.arg(tenant_id)::uuid
FOR UPDATE;

-- name: InsertDistributionRules :execrows
-- A first write that lost the race to a rival writes no row: the caller replaces the rival's rules instead.
INSERT INTO crm.distribution_rules (tenant_id, rules, cap_open_leads, fallback_membership_id, first_call_hours, version, updated_at, updated_by_membership_id)
VALUES (sqlc.arg(tenant_id)::uuid, sqlc.arg(rules)::jsonb, sqlc.narg(cap_open_leads)::int, sqlc.narg(fallback_membership_id)::uuid,
        sqlc.narg(first_call_hours)::int, sqlc.arg(version)::bigint, sqlc.arg(updated_at)::timestamptz, sqlc.arg(updated_by_membership_id)::uuid)
ON CONFLICT (tenant_id) DO NOTHING;

-- name: UpdateDistributionRules :exec
UPDATE crm.distribution_rules
SET    rules = sqlc.arg(rules)::jsonb, cap_open_leads = sqlc.narg(cap_open_leads)::int, fallback_membership_id = sqlc.narg(fallback_membership_id)::uuid,
       first_call_hours = sqlc.narg(first_call_hours)::int, version = sqlc.arg(version)::bigint, updated_at = sqlc.arg(updated_at)::timestamptz,
       updated_by_membership_id = sqlc.arg(updated_by_membership_id)::uuid
WHERE  tenant_id = sqlc.arg(tenant_id)::uuid;

-- name: InsertDistributionPick :execrows
-- Once per lead: the rows written say whether this call is the one that decided.
INSERT INTO crm.distribution_picks (tenant_id, lead_id, member, rule_index, picked_at)
VALUES (sqlc.arg(tenant_id)::uuid, sqlc.arg(lead_id)::uuid, sqlc.narg(member)::uuid, sqlc.narg(rule_index)::int, sqlc.arg(picked_at)::timestamptz)
ON CONFLICT (tenant_id, lead_id) DO NOTHING;

-- name: ReleaseDistributionPick :many
-- Frees the pick of a member who could not take the lead; no row when the pick is no longer that member's (a replay).
UPDATE crm.distribution_picks
SET    member = NULL, rule_index = NULL, refused = array_append(refused, member)
WHERE  tenant_id = sqlc.arg(tenant_id)::uuid AND lead_id = sqlc.arg(lead_id)::uuid AND member = sqlc.arg(member)::uuid
RETURNING refused;

-- name: RepickDistributionLead :exec
UPDATE crm.distribution_picks
SET    member = sqlc.arg(member)::uuid, rule_index = sqlc.arg(rule_index)::int, picked_at = sqlc.arg(picked_at)::timestamptz
WHERE  tenant_id = sqlc.arg(tenant_id)::uuid AND lead_id = sqlc.arg(lead_id)::uuid;

-- name: CountOpenLeadsByMember :many
-- The open leads (not converted, not lost) each of the members holds, and the leads the rules picked them for that no assignment has
-- reached yet (routing and assigning are two steps: a burst must count what it already promised).
-- The picks are reached from the company's waiting leads, so the cost follows the pool and not the picks ever made.
-- OFFSET 0 keeps the probe one lead at a time by primary key: the planner overestimates a company's waiting leads (it takes
-- company and "unassigned" as independent) and would otherwise hash the whole pick history.
SELECT member, sum(n)::bigint AS open_leads
FROM (
    SELECT assignee_membership_id AS member, count(*) AS n
    FROM   crm.crm_leads
    WHERE  tenant_id = sqlc.arg(tenant_id)::uuid
    AND    assignee_membership_id = ANY(sqlc.arg(members)::uuid[])
    AND    stage NOT IN ('converted', 'lost')
    AND    stage <> 'merged'
    GROUP  BY assignee_membership_id
    UNION ALL
    SELECT p.member, count(*)
    FROM   crm.crm_leads l
    CROSS  JOIN LATERAL (
        SELECT dp.member
        FROM   crm.distribution_picks dp
        WHERE  dp.tenant_id = l.tenant_id AND dp.lead_id = l.id
        OFFSET 0
    ) p
    WHERE  l.tenant_id = sqlc.arg(tenant_id)::uuid
    AND    l.assignee_membership_id IS NULL
    AND    l.stage NOT IN ('converted', 'lost')
    AND    l.stage <> 'merged'
    AND    p.member = ANY(sqlc.arg(members)::uuid[])
    GROUP  BY p.member
) t
GROUP  BY member;

-- name: GetLeadRoutingFacts :one
SELECT pincode, district, COALESCE(state_code, '')::text AS state_code, assignee_membership_id, stage, last_contacted_at,
       (pending_owner_mobile IS NOT NULL OR pending_owner_email IS NOT NULL)::boolean AS awaiting_owner
FROM   crm.crm_leads
WHERE  tenant_id = sqlc.arg(tenant_id)::uuid AND id = sqlc.arg(lead_id)::uuid;

-- name: LeadHasPendingReminder :one
SELECT EXISTS (SELECT 1 FROM crm.reminders WHERE tenant_id = sqlc.arg(tenant_id)::uuid AND lead_id = sqlc.arg(lead_id)::uuid AND state = 'pending')::boolean;
