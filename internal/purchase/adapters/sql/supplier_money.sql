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

-- name: ListTargetSuppliers :many
-- The supplier of each bill and opening payable a credit write names, in one read before any of them is locked, so a
-- write under one supplier's money lock never locks another supplier's row (the lock rule's R2). A row's supplier is
-- never written after its insert, so the read cannot be stale. One probe of the table's primary key per asked id
-- (`id = x.id LIMIT 1`, exact: id is the key), the company checked outside the probe, as ListLeadContactsByIDs: written
-- as `tenant_id = $1 AND id = ANY($2)` the planner read the ids as a bitmap over the company. Each asked id is taken
-- once; an unknown or another company's id answers nothing.
SELECT 'bill'::text AS target_kind, t.id, t.supplier_id
FROM   (SELECT DISTINCT unnest(sqlc.arg('bill_ids')::uuid[]) AS id) x
CROSS  JOIN LATERAL (SELECT b.id, b.tenant_id, b.supplier_id
                     FROM   purchase.bills b
                     WHERE  b.id = x.id
                     LIMIT  1) t
WHERE  t.tenant_id = sqlc.arg('tenant_id')::uuid
UNION ALL
SELECT 'opening'::text AS target_kind, t.id, t.supplier_id
FROM   (SELECT DISTINCT unnest(sqlc.arg('opening_ids')::uuid[]) AS id) x
CROSS  JOIN LATERAL (SELECT o.id, o.tenant_id, o.supplier_id
                     FROM   purchase.opening_payables o
                     WHERE  o.id = x.id
                     LIMIT  1) t
WHERE  t.tenant_id = sqlc.arg('tenant_id')::uuid;

-- name: ListTargetBalances :many
-- How each bill and opening payable a payment names stands, in one read under the supplier's money lock, before the
-- payment's first write (record payment's check of its lines): exactly what the line rules read. A bill: its review
-- hold, bill date and outstanding (kind and open_paise blank). An opening payable: its kind, open_paise, bill date and
-- outstanding (review blank). Their money moves only under the lock the reader holds, so the read stands until the
-- write. Shaped as ListTargetSuppliers: one probe of the table's primary key per asked id, the company checked outside
-- the probe; each asked id is taken once; an unknown or another company's id answers nothing.
SELECT 'bill'::text AS target_kind, t.id, t.review, ''::text AS kind, 0::bigint AS open_paise, t.bill_date, t.outstanding_paise
FROM   (SELECT DISTINCT unnest(sqlc.arg('bill_ids')::uuid[]) AS id) x
CROSS  JOIN LATERAL (SELECT b.id, b.tenant_id, b.review, b.bill_date, b.outstanding_paise
                     FROM   purchase.bills b
                     WHERE  b.id = x.id
                     LIMIT  1) t
WHERE  t.tenant_id = sqlc.arg('tenant_id')::uuid
UNION ALL
SELECT 'opening'::text AS target_kind, t.id, ''::text AS review, t.kind, t.open_paise, t.bill_date, t.outstanding_paise
FROM   (SELECT DISTINCT unnest(sqlc.arg('opening_ids')::uuid[]) AS id) x
CROSS  JOIN LATERAL (SELECT o.id, o.tenant_id, o.kind, o.open_paise, o.bill_date, o.outstanding_paise
                     FROM   purchase.opening_payables o
                     WHERE  o.id = x.id
                     LIMIT  1) t
WHERE  t.tenant_id = sqlc.arg('tenant_id')::uuid;
