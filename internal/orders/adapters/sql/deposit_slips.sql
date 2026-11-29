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
       created_by_membership_id, created_at, updated_at
FROM   orders.deposit_slips
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    id        = sqlc.arg('id');

-- name: GetDepositSlipForUpdate :one
SELECT id, tenant_id, number_seq, bank_account_id, bank_label, state, deposit_on,
       created_by_membership_id, created_at, updated_at
FROM   orders.deposit_slips
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    id        = sqlc.arg('id')
FOR    UPDATE;

-- name: UpdateDepositSlip :exec
UPDATE orders.deposit_slips
SET    state = sqlc.arg('state'), deposit_on = sqlc.narg('deposit_on'), updated_at = sqlc.arg('updated_at')
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    id        = sqlc.arg('id');

-- name: ListDepositSlipsPage :many
-- Newest first, keyset on (created_at, id) through idx_orders_deposit_slips_list.
SELECT id, tenant_id, number_seq, bank_account_id, bank_label, state, deposit_on,
       created_by_membership_id, created_at, updated_at
FROM   orders.deposit_slips
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    (NOT sqlc.arg('has_cursor')::boolean
        OR (created_at, id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid))
ORDER  BY created_at DESC, id DESC
LIMIT  sqlc.arg('row_limit');

-- name: InsertDepositSlipCheque :exec
INSERT INTO orders.deposit_slip_cheques (tenant_id, slip_id, cheque_id, amount_paise, draft, created_by_membership_id)
VALUES (sqlc.arg('tenant_id'), sqlc.arg('slip_id'), sqlc.arg('cheque_id'), sqlc.arg('amount_paise'), sqlc.arg('draft'), sqlc.arg('created_by'));

-- name: DeleteDepositSlipCheques :exec
DELETE FROM orders.deposit_slip_cheques
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    slip_id   = sqlc.arg('slip_id');

-- name: CloseDepositSlipCheques :exec
-- The slip is deposited: its cheques leave the "on an open slip" set.
UPDATE orders.deposit_slip_cheques
SET    draft = false
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    slip_id   = sqlc.arg('slip_id');

-- name: ListDepositSlipCheques :many
-- The cheques of one slip with what a printed slip shows of each.
SELECT s.cheque_id, s.amount_paise, c.cheque_number, c.drawee_bank, c.drawer_name, c.cheque_date, c.state
FROM   orders.deposit_slip_cheques s
JOIN   orders.cheques c ON c.tenant_id = s.tenant_id AND c.id = s.cheque_id
WHERE  s.tenant_id = sqlc.arg('tenant_id')
AND    s.slip_id   = sqlc.arg('slip_id')
ORDER  BY c.cheque_date, c.id;
