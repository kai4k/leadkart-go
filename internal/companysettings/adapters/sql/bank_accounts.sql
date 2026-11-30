-- companysettings module — the company's bank accounts (migration 20261130040006).
-- Tenant scoping is enforced by RLS; every WHERE keys on tenant_id anyway.

-- name: InsertBankAccount :exec
INSERT INTO companysettings.bank_accounts (
    id, tenant_id, name, bank, branch, ifsc, account_number, active, created_at, updated_at, created_by_membership_id
) VALUES (
    sqlc.arg('id'), sqlc.arg('tenant_id'), sqlc.arg('name'), sqlc.arg('bank'), sqlc.arg('branch'), sqlc.arg('ifsc'),
    sqlc.arg('account_number'), sqlc.arg('active'), sqlc.arg('created_at'), sqlc.arg('updated_at'), sqlc.arg('created_by')
);

-- name: GetBankAccountForUpdate :one
SELECT id, tenant_id, name, bank, branch, ifsc, account_number, active, created_at, updated_at, created_by_membership_id
FROM   companysettings.bank_accounts
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    id        = sqlc.arg('id')
FOR    UPDATE;

-- name: GetBankAccount :one
SELECT id, tenant_id, name, bank, branch, ifsc, account_number, active, created_at, updated_at, created_by_membership_id
FROM   companysettings.bank_accounts
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    id        = sqlc.arg('id');

-- name: UpdateBankAccount :exec
UPDATE companysettings.bank_accounts
SET    name = sqlc.arg('name'), bank = sqlc.arg('bank'), branch = sqlc.arg('branch'), ifsc = sqlc.arg('ifsc'),
       account_number = sqlc.arg('account_number'), active = sqlc.arg('active'), updated_at = sqlc.arg('updated_at')
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    id        = sqlc.arg('id');

-- name: ListBankAccountsPage :many
-- Newest first, keyset on (created_at, id) through idx_companysettings_bank_accounts_tenant.
SELECT id, tenant_id, name, bank, branch, ifsc, account_number, active, created_at, updated_at, created_by_membership_id
FROM   companysettings.bank_accounts
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    (NOT sqlc.arg('has_cursor')::boolean
        OR (created_at, id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid))
ORDER  BY created_at DESC, id DESC
LIMIT  sqlc.arg('row_limit');
