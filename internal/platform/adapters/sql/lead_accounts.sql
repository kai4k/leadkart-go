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
-- One ledger row per purchase_id: the account's final answer. 0 rows means the purchase was answered before (charged or
-- declined, whatever the entitlement says now): the repository answers
-- ErrEntryExists and writes nothing else (the conflict does not abort the transaction).
INSERT INTO platform.lead_account_entries (
    id, tenant_id, kind, purchase_id, amount_paisa, list_price_paisa, balance_after_paisa, allowance_used_after, at, code
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10
)
ON CONFLICT (purchase_id) DO NOTHING;

-- Staff's list of company entitlements (ADR 00NN, list sort and filter): one statement per offered sort, each walking
-- its own index, every one bound by a keyset (the first page included). modes (NULL = off) and the company-name range
-- (NULL = off) are optional; ended is a date pair bound always, so no catch-all arm stands over the sort: a company with
-- no end date counts as ending on no_end, and the rows kept end before ends_before (off: no_end the first day,
-- ends_before the last; on: no_end the last, ends_before today, so only companies whose end date has passed).

-- name: ListLeadAccountsByAllowanceUsedDesc :many
SELECT tenant_id, company_name, company_name_key, company_slug, pricing_mode, allowance_total, allowance_used, ends_on,
       daily_cap, used_on, used_today, entitlement_set_at, entitlement_set_by_person_id
FROM   platform.lead_accounts
WHERE  (allowance_used, tenant_id) < (sqlc.arg('cursor_num')::int, sqlc.arg('cursor_id')::uuid)
AND    (sqlc.narg('modes')::text[] IS NULL OR pricing_mode = ANY(sqlc.narg('modes')::text[]))
AND    COALESCE(ends_on, sqlc.arg('no_end')::date) < sqlc.arg('ends_before')::date
AND    (sqlc.narg('q_from')::text IS NULL OR (company_name_key >= sqlc.narg('q_from')::text AND company_name_key < sqlc.narg('q_to')::text))
ORDER  BY allowance_used DESC, tenant_id DESC
LIMIT  sqlc.arg('page_size');

-- name: ListLeadAccountsByEndsOnAsc :many
-- The rows that have an end date, soonest first.
SELECT tenant_id, company_name, company_name_key, company_slug, pricing_mode, allowance_total, allowance_used, ends_on,
       daily_cap, used_on, used_today, entitlement_set_at, entitlement_set_by_person_id
FROM   platform.lead_accounts
WHERE  ends_on IS NOT NULL
AND    (ends_on, tenant_id) > (sqlc.arg('cursor_date')::date, sqlc.arg('cursor_id')::uuid)
AND    (sqlc.narg('modes')::text[] IS NULL OR pricing_mode = ANY(sqlc.narg('modes')::text[]))
AND    COALESCE(ends_on, sqlc.arg('no_end')::date) < sqlc.arg('ends_before')::date
AND    (sqlc.narg('q_from')::text IS NULL OR (company_name_key >= sqlc.narg('q_from')::text AND company_name_key < sqlc.narg('q_to')::text))
ORDER  BY ends_on ASC, tenant_id ASC
LIMIT  sqlc.arg('page_size');

-- name: ListLeadAccountsWithoutEndAsc :many
-- The null segment of the end-date sort: no end date (unlimited in time), last ascending, by id.
SELECT tenant_id, company_name, company_name_key, company_slug, pricing_mode, allowance_total, allowance_used, ends_on,
       daily_cap, used_on, used_today, entitlement_set_at, entitlement_set_by_person_id
FROM   platform.lead_accounts
WHERE  ends_on IS NULL
AND    tenant_id > sqlc.arg('cursor_id')::uuid
AND    (sqlc.narg('modes')::text[] IS NULL OR pricing_mode = ANY(sqlc.narg('modes')::text[]))
AND    sqlc.arg('no_end')::date < sqlc.arg('ends_before')::date
AND    (sqlc.narg('q_from')::text IS NULL OR (company_name_key >= sqlc.narg('q_from')::text AND company_name_key < sqlc.narg('q_to')::text))
ORDER  BY tenant_id ASC
LIMIT  sqlc.arg('page_size');

-- name: ListLeadAccountsByCompanyNameAsc :many
SELECT tenant_id, company_name, company_name_key, company_slug, pricing_mode, allowance_total, allowance_used, ends_on,
       daily_cap, used_on, used_today, entitlement_set_at, entitlement_set_by_person_id
FROM   platform.lead_accounts
WHERE  (company_name_key, tenant_id) > (sqlc.arg('cursor_text')::text, sqlc.arg('cursor_id')::uuid)
AND    (sqlc.narg('modes')::text[] IS NULL OR pricing_mode = ANY(sqlc.narg('modes')::text[]))
AND    COALESCE(ends_on, sqlc.arg('no_end')::date) < sqlc.arg('ends_before')::date
AND    (sqlc.narg('q_from')::text IS NULL OR (company_name_key >= sqlc.narg('q_from')::text AND company_name_key < sqlc.narg('q_to')::text))
ORDER  BY company_name_key ASC, tenant_id ASC
LIMIT  sqlc.arg('page_size');

-- name: GetLeadAccountEntryByPurchase :one
-- The account's recorded answer for a purchase. A redelivered request repeats it, never recomputes it.
SELECT kind, amount_paisa, list_price_paisa, balance_after_paisa, allowance_used_after, at, code
FROM   platform.lead_account_entries
WHERE  tenant_id = $1 AND purchase_id = $2;
