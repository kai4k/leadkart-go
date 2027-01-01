-- Orders module — deposit slips (migration 20261130040004). A slip batches in-hand cheques for one
-- company bank account. Tenant scoping is enforced by RLS; every WHERE keys on tenant_id anyway.

-- name: InsertDepositSlip :exec
INSERT INTO orders.deposit_slips (
    id, tenant_id, number_seq, bank_account_id, bank_label, state, deposit_on,
    created_by_membership_id, created_at, updated_at
) VALUES (
    sqlc.arg('id'), sqlc.arg('tenant_id'), sqlc.arg('number_seq'), sqlc.arg('bank_account_id'),
    sqlc.arg('bank_label'), sqlc.arg('state'), sqlc.narg('deposit_on'),
    sqlc.arg('created_by'), sqlc.arg('created_at'), sqlc.arg('updated_at')
);

-- name: GetDepositSlip :one
SELECT id, tenant_id, number_seq, bank_account_id, bank_label, state, deposit_on,
       created_by_membership_id, created_at, updated_at, seller, bank_account
FROM   orders.deposit_slips
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    id        = sqlc.arg('id');

-- name: GetDepositSlipForUpdate :one
-- The slip row (N). FOR NO KEY UPDATE: UpdateDepositSlip writes the state and the deposit day only (never the key or
-- number_seq), so a slip-cheque line naming the slip (FOR KEY SHARE) never waits for the slip's writer.
SELECT id, tenant_id, number_seq, bank_account_id, bank_label, state, deposit_on,
       created_by_membership_id, created_at, updated_at, seller, bank_account
FROM   orders.deposit_slips
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    id        = sqlc.arg('id')
FOR    NO KEY UPDATE;

-- name: UpdateDepositSlip :exec
UPDATE orders.deposit_slips
SET    state = sqlc.arg('state'), deposit_on = sqlc.narg('deposit_on'), updated_at = sqlc.arg('updated_at'),
       seller = sqlc.narg('seller')::jsonb, bank_account = sqlc.narg('bank_account')::jsonb
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    id        = sqlc.arg('id');

-- name: ListDepositSlipsPage :many
-- Newest first, keyset on (created_at, id) through idx_orders_deposit_slips_list.
-- Each row carries its cheque count and total: one primary-key-prefix probe per row of the page.
SELECT s.id, s.number_seq, s.bank_account_id, s.bank_label, s.state, s.deposit_on, s.created_at, s.updated_at,
       agg.cheque_count, agg.total_paise
FROM   orders.deposit_slips s
CROSS  JOIN LATERAL (
         SELECT count(*)::int AS cheque_count, COALESCE(sum(c.amount_paise), 0)::bigint AS total_paise
         FROM   orders.deposit_slip_cheques c
         WHERE  c.tenant_id = s.tenant_id AND c.slip_id = s.id) agg
WHERE  s.tenant_id = sqlc.arg('tenant_id')
AND    (NOT sqlc.arg('has_cursor')::boolean
        OR (s.created_at, s.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid))
ORDER  BY s.created_at DESC, s.id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ListDepositSlipsFilteredPage :many
-- ListDepositSlipsPage with its filters (ADR 0089): each is off when NULL and only thins the walk of
-- idx_orders_deposit_slips_list (a company makes a few slips a day); a number is exact, through UNIQUE (tenant_id,
-- number_seq). The catch-all arms make a generic plan read the whole company and sort, so the reader plans it custom
-- (pg.Transactor.JoinTxPgxTenantCustomPlans).
SELECT s.id, s.number_seq, s.bank_account_id, s.bank_label, s.state, s.deposit_on, s.created_at, s.updated_at,
       agg.cheque_count, agg.total_paise
FROM   orders.deposit_slips s
CROSS  JOIN LATERAL (
         SELECT count(*)::int AS cheque_count, COALESCE(sum(c.amount_paise), 0)::bigint AS total_paise
         FROM   orders.deposit_slip_cheques c
         WHERE  c.tenant_id = s.tenant_id AND c.slip_id = s.id) agg
WHERE  s.tenant_id = sqlc.arg('tenant_id')
AND    (sqlc.narg('bank_account_ids')::uuid[] IS NULL OR s.bank_account_id = ANY (sqlc.narg('bank_account_ids')::uuid[]))
AND    (sqlc.narg('states')::text[] IS NULL OR s.state = ANY (sqlc.narg('states')::text[]))
AND    (sqlc.narg('created_from')::timestamptz IS NULL OR s.created_at >= sqlc.narg('created_from')::timestamptz)
AND    (sqlc.narg('created_to')::timestamptz IS NULL OR s.created_at < sqlc.narg('created_to')::timestamptz)
AND    (sqlc.narg('number_seq')::bigint IS NULL OR s.number_seq = sqlc.narg('number_seq')::bigint)
AND    (NOT sqlc.arg('has_cursor')::boolean
        OR (s.created_at, s.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid))
ORDER  BY s.created_at DESC, s.id DESC
LIMIT  sqlc.arg('row_limit');

-- name: InsertDepositSlipCheque :exec
INSERT INTO orders.deposit_slip_cheques (tenant_id, slip_id, cheque_id, amount_paise, draft, created_by_membership_id)
VALUES (sqlc.arg('tenant_id'), sqlc.arg('slip_id'), sqlc.arg('cheque_id'), sqlc.arg('amount_paise'), sqlc.arg('draft'), sqlc.arg('created_by'));

-- name: DeleteDepositSlipCheques :exec
DELETE FROM orders.deposit_slip_cheques
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    slip_id   = sqlc.arg('slip_id');

-- name: OpenSlipOfCheque :many
-- The draft slip a cheque is on, if any (at most one: uq_orders_deposit_slip_cheques_open).
SELECT s.number_seq
FROM   orders.deposit_slip_cheques l
JOIN   orders.deposit_slips s ON s.tenant_id = l.tenant_id AND s.id = l.slip_id
WHERE  l.tenant_id = sqlc.arg('tenant_id')
AND    l.cheque_id = sqlc.arg('cheque_id')
AND    l.draft
LIMIT  1;

-- name: ListDepositSlipCheques :many
-- The cheques of one slip with what a printed slip shows of each.
SELECT s.cheque_id, s.amount_paise, c.cheque_number, c.drawee_bank, c.drawer_name, c.cheque_date, c.state
FROM   orders.deposit_slip_cheques s
JOIN   orders.cheques c ON c.tenant_id = s.tenant_id AND c.id = s.cheque_id
WHERE  s.tenant_id = sqlc.arg('tenant_id')
AND    s.slip_id   = sqlc.arg('slip_id')
ORDER  BY c.cheque_date, c.id;
