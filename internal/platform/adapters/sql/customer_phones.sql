-- Platform module — each company's customers' phones (migration 20261231900203), projected from crm.customer_phones_set.v1.
-- The marketplace does not offer a company the listing of its own customer's number (PBI-19).

-- name: UpsertTenantCustomerPhones :exec
-- One row per CRM lead. An older fact changes nothing, so a replay, in any order, ends at the same rows.
INSERT INTO platform.tenant_customer_phones (tenant_id, crm_lead_id, mobile_e164, occurred_at)
SELECT sqlc.arg(tenant)::uuid, unnest(sqlc.arg(crm_lead_ids)::uuid[]), unnest(sqlc.arg(mobiles)::text[]), sqlc.arg(occurred_at)::timestamptz
ON CONFLICT (tenant_id, crm_lead_id) DO UPDATE
SET    mobile_e164 = EXCLUDED.mobile_e164, occurred_at = EXCLUDED.occurred_at
WHERE  platform.tenant_customer_phones.occurred_at <= EXCLUDED.occurred_at;

-- name: LeadHiddenAsOwnCustomer :one
-- The lead's number is a customer's of the company and the company holds no purchase of the lead (a bought lead stays its own).
SELECT EXISTS (
    SELECT 1
    FROM   platform.platform_leads pl
    JOIN   platform.tenant_customer_phones c ON c.tenant_id = sqlc.arg(tenant)::uuid AND c.mobile_e164 = pl.mobile_e164
    WHERE  pl.id = sqlc.arg(id)::uuid
      AND  NOT EXISTS (SELECT 1 FROM platform.lead_purchases lp
                       WHERE lp.lead_id = pl.id AND lp.tenant_id = sqlc.arg(tenant)::uuid AND lp.state <> 'failed')
)::boolean AS hidden;
