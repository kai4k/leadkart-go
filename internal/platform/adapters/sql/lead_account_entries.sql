-- Platform module — the company's allowance statement (GET /lead-wallet/entries). Read in the company's scope. The ledger's
-- declined entries are never listed (a refusal moved nothing). The lead's masked name and city come from platform's own
-- tables through the purchase, only for a purchase that did not fail (the company still owns the lead); otherwise NULL.
-- One statement per offered sort over idx_lae_tenant_at, each bound by a keyset (the first page included).

-- name: ListAccountEntriesNewest :many
-- at, newest first (the default).
SELECT e.id, e.kind, e.purchase_id, e.amount_paisa, e.list_price_paisa, e.balance_after_paisa, e.allowance_used_after, e.at,
       lp.lead_id AS owned_lead_id, pl.masked_name AS lead_masked_name, pl.city AS lead_city
FROM   platform.lead_account_entries e
LEFT   JOIN platform.lead_purchases lp ON lp.id = e.purchase_id AND lp.state <> 'failed'
LEFT   JOIN platform.platform_leads pl ON pl.id = lp.lead_id
WHERE  e.tenant_id = sqlc.arg(tenant)::uuid AND e.kind <> 'declined'
AND    (sqlc.narg(kinds)::text[] IS NULL OR e.kind = ANY(sqlc.narg(kinds)::text[]))
AND    (sqlc.narg(from_at)::timestamptz IS NULL OR e.at >= sqlc.narg(from_at)::timestamptz)
AND    (sqlc.narg(to_at)::timestamptz IS NULL OR e.at < sqlc.narg(to_at)::timestamptz)
AND    (e.at, e.id) < (sqlc.arg(cursor_time)::timestamptz, sqlc.arg(cursor_id)::uuid)
ORDER  BY e.at DESC, e.id DESC
LIMIT  sqlc.arg(page_size);

-- name: ListAccountEntriesOldest :many
-- at, oldest first.
SELECT e.id, e.kind, e.purchase_id, e.amount_paisa, e.list_price_paisa, e.balance_after_paisa, e.allowance_used_after, e.at,
       lp.lead_id AS owned_lead_id, pl.masked_name AS lead_masked_name, pl.city AS lead_city
FROM   platform.lead_account_entries e
LEFT   JOIN platform.lead_purchases lp ON lp.id = e.purchase_id AND lp.state <> 'failed'
LEFT   JOIN platform.platform_leads pl ON pl.id = lp.lead_id
WHERE  e.tenant_id = sqlc.arg(tenant)::uuid AND e.kind <> 'declined'
AND    (sqlc.narg(kinds)::text[] IS NULL OR e.kind = ANY(sqlc.narg(kinds)::text[]))
AND    (sqlc.narg(from_at)::timestamptz IS NULL OR e.at >= sqlc.narg(from_at)::timestamptz)
AND    (sqlc.narg(to_at)::timestamptz IS NULL OR e.at < sqlc.narg(to_at)::timestamptz)
AND    (e.at, e.id) > (sqlc.arg(cursor_time)::timestamptz, sqlc.arg(cursor_id)::uuid)
ORDER  BY e.at ASC, e.id ASC
LIMIT  sqlc.arg(page_size);
