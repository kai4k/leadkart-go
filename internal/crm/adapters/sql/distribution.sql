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

-- name: InsertDistributionRules :exec
INSERT INTO crm.distribution_rules (tenant_id, rules, cap_open_leads, fallback_membership_id, first_call_hours, version, updated_at, updated_by_membership_id)
VALUES (sqlc.arg(tenant_id)::uuid, sqlc.arg(rules)::jsonb, sqlc.narg(cap_open_leads)::int, sqlc.narg(fallback_membership_id)::uuid,
        sqlc.narg(first_call_hours)::int, sqlc.arg(version)::bigint, sqlc.arg(updated_at)::timestamptz, sqlc.arg(updated_by_membership_id)::uuid);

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

-- name: CountOpenLeadsByMember :many
-- The open leads (not converted, not lost) each of the members holds.
SELECT assignee_membership_id AS member, count(*)::bigint AS open_leads
FROM   crm.crm_leads
WHERE  tenant_id = sqlc.arg(tenant_id)::uuid
AND    assignee_membership_id = ANY(sqlc.arg(members)::uuid[])
AND    stage NOT IN ('converted', 'lost')
GROUP  BY assignee_membership_id;

-- name: GetLeadRoutingFacts :one
SELECT pincode, district, COALESCE(state_code, '')::text AS state_code, assignee_membership_id, stage, last_contacted_at
FROM   crm.crm_leads
WHERE  tenant_id = sqlc.arg(tenant_id)::uuid AND id = sqlc.arg(lead_id)::uuid;

-- name: LeadHasPendingReminder :one
SELECT EXISTS (SELECT 1 FROM crm.reminders WHERE tenant_id = sqlc.arg(tenant_id)::uuid AND lead_id = sqlc.arg(lead_id)::uuid AND state = 'pending')::boolean;
