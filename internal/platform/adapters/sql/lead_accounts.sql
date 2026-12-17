-- Platform module lead-account queries (design w2-marketplace, call 2). The account is one aggregate under one row
-- lock; see lead_account_repository_pg.go.

-- name: InsertLeadAccount :execrows
-- The company's first account. 0 rows when it already has one (a replayed registration): the repository answers
-- ErrExists and the transaction stays usable.
INSERT INTO platform.lead_accounts (
    tenant_id, company_name, company_slug, balance_paisa, pricing_mode, allowance_total, allowance_used,
    ends_on, daily_cap, used_on, used_today, version, created_at, updated_at,
    entitlement_set_at, entitlement_set_by_person_id
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, 1, $12, $13, $14, $15
)
ON CONFLICT (tenant_id) DO NOTHING;

-- name: GetLeadAccount :one
SELECT tenant_id, company_name, company_slug, balance_paisa, pricing_mode, allowance_total, allowance_used,
       ends_on, daily_cap, used_on, used_today, version, created_at, updated_at,
       entitlement_set_at, entitlement_set_by_person_id
FROM   platform.lead_accounts
WHERE  tenant_id = $1;

-- name: GetLeadAccountForUpdate :one
-- The row lock a charge, a rename and an entitlement change take: two purchases of one company run in turn.
SELECT tenant_id, company_name, company_slug, balance_paisa, pricing_mode, allowance_total, allowance_used,
       ends_on, daily_cap, used_on, used_today, version, created_at, updated_at,
       entitlement_set_at, entitlement_set_by_person_id
FROM   platform.lead_accounts
WHERE  tenant_id = $1
FOR UPDATE;

-- name: UpdateLeadAccount :execrows
UPDATE platform.lead_accounts
SET    company_name                 = sqlc.arg(company_name),
       balance_paisa                = sqlc.arg(balance_paisa),
       pricing_mode                 = sqlc.arg(pricing_mode),
       allowance_total              = sqlc.narg(allowance_total),
       allowance_used               = sqlc.arg(allowance_used),
       ends_on                      = sqlc.narg(ends_on),
       daily_cap                    = sqlc.narg(daily_cap),
       used_on                      = sqlc.narg(used_on),
       used_today                   = sqlc.arg(used_today),
       version                      = version + 1,
       updated_at                   = sqlc.arg(updated_at),
       entitlement_set_at           = sqlc.narg(entitlement_set_at),
       entitlement_set_by_person_id = sqlc.narg(entitlement_set_by_person_id)
WHERE  tenant_id = sqlc.arg(tenant_id);

-- name: InsertLeadAccountEntry :execrows
-- One ledger row per (purchase_id, kind). 0 rows means the charge ran before: the repository answers
-- ErrEntryExists and writes nothing else (the conflict does not abort the transaction).
INSERT INTO platform.lead_account_entries (
    id, tenant_id, kind, purchase_id, amount_paisa, list_price_paisa, balance_after_paisa, allowance_used_after, at
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9
)
ON CONFLICT (purchase_id, kind) DO NOTHING;
