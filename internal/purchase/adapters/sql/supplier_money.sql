-- Purchase module — the supplier's money lock (owner 2026-12-15: one write = one aggregate under one lock). A
-- supplier's money is one aggregate: its payments, the credit applications and their reversals, its bills' paid,
-- debited and outstanding, its debit notes' credit not yet applied and its opening payables' settlement. Every write
-- that changes any of it takes this lock, and only this one, first in its transaction.

-- name: LockSupplierMoney :exec
-- A transaction-scoped advisory lock on (tenant, supplier), held to the end of the transaction. Its key namespace
-- ('purchase.supplier_money:') is its own, apart from Orders' customer lock. The ids are cast to uuid and back so the
-- key is the canonical text of each, whatever case the caller wrote.
SELECT pg_advisory_xact_lock(hashtextextended(
    'purchase.supplier_money:' || sqlc.arg('tenant_id')::uuid::text || ':' || sqlc.arg('supplier_id')::uuid::text, 0));

-- name: SupplierMoneyLockHeld :one
-- Whether THIS transaction holds the supplier's money lock (LockSupplierMoney's key): a granted advisory lock of this
-- backend whose 64-bit key (classid high, objid low, objsubid 1) is the same hash. A money row's update asks it, so a
-- money write that forgot the lock fails instead of racing.
SELECT EXISTS (
    SELECT 1
    FROM   pg_catalog.pg_locks l
    WHERE  l.locktype = 'advisory'
    AND    l.pid      = pg_backend_pid()
    AND    l.database = (SELECT d.oid FROM pg_catalog.pg_database d WHERE d.datname = current_database())
    AND    l.granted
    AND    l.objsubid = 1
    AND    ((l.classid::bigint << 32) | l.objid::bigint)
           = hashtextextended('purchase.supplier_money:' || sqlc.arg('tenant_id')::uuid::text || ':' || sqlc.arg('supplier_id')::uuid::text, 0)
)::boolean AS held;
