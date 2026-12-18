-- Purchase module — supplier payments (append-only) and debit notes.

-- name: InsertSupplierPayment :exec
INSERT INTO purchase.supplier_payments (
    id, tenant_id, number_seq, supplier_id, amount_paise, method, reference, paid_on,
    on_account_paise, created_at, created_by_membership_id, operator_person_id
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12);

-- name: GetSupplierPaymentByID :one
SELECT id, tenant_id, number_seq, supplier_id, amount_paise, method, reference, paid_on,
       on_account_paise, version, created_at, created_by_membership_id, cancelled_at, cancel_reason, cancelled_by_membership_id,
       cancelled_by_operator_person_id, operator_person_id
FROM   purchase.supplier_payments
WHERE  id = $1;

-- name: GetSupplierPaymentByIDForUpdate :one
SELECT id, tenant_id, number_seq, supplier_id, amount_paise, method, reference, paid_on,
       on_account_paise, version, created_at, created_by_membership_id, cancelled_at, cancel_reason, cancelled_by_membership_id,
       cancelled_by_operator_person_id, operator_person_id
FROM   purchase.supplier_payments
WHERE  id = $1
FOR UPDATE;

-- name: UpdateSupplierPayment :exec
-- What moves on a payment: the money held on account (set against bills as credit is applied, given back as an
-- application is reversed) and its cancellation (when, why, and by whom: a member or the operator person; all NULL or
-- empty while it stands).
UPDATE purchase.supplier_payments SET on_account_paise = $2, version = $3, cancelled_at = $4, cancel_reason = $5,
       cancelled_by_membership_id = $6, cancelled_by_operator_person_id = $7
WHERE id = $1;

-- name: ListSupplierPaymentsByDateDesc :many
-- The supplier payments list (GET /purchase/payments) sorted by the payment's date (ADR 0089, list sort and filter), newest first: keyset on (paid_on, id) DESC,
-- the first page included (a bound above or below every row, never a NULL arm). One statement per sort and direction, each
-- served by its own index (idx_purchase_payments_tenant_paid_on). Filters are off at their neutral value and every arm folds under a custom plan (the reader
-- plans custom): no statuses or methods = every one; a NULL paid_from or paid_to = open end;
-- a supplier's, a typed text's are the statements beside this one (ListSupplierPaymentsOfSuppliers, ListSupplierPaymentsMatching: a seek walk per supplier, no Sort of a multi-page set). status is the stored derived status, one of cancelled | applied |
-- unapplied | partly_applied. A cancelled payment stays listed with its cancelled_at (kept with its number, its money no
-- longer counted). The supplier's name is a scalar subquery, one probe of the suppliers' key per page row (a join would let the planner start from the suppliers). EXPLAIN-gated per sort and filter shape (payments_list_explain_integration_test.go).
SELECT p.id, p.number_seq, p.supplier_id,
       (SELECT s.name FROM purchase.suppliers s WHERE s.id = p.supplier_id)::text AS supplier_name,
       p.amount_paise, p.method, p.reference, p.paid_on, p.on_account_paise, p.created_at, p.cancelled_at
FROM   purchase.supplier_payments p
WHERE  p.tenant_id = sqlc.arg('tenant_id')
AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR p.method = ANY(sqlc.arg('methods')::text[]))
AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR p.status = ANY(sqlc.arg('statuses')::text[]))
AND    (sqlc.narg('paid_from')::date IS NULL OR p.paid_on >= sqlc.narg('paid_from')::date)
AND    (sqlc.narg('paid_to')::date IS NULL OR p.paid_on <= sqlc.narg('paid_to')::date)
AND    (p.paid_on, p.id) < (sqlc.arg('cursor_date')::date, sqlc.arg('cursor_id')::uuid)
ORDER  BY p.paid_on DESC, p.id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ListSupplierPaymentsByDateAsc :many
-- The supplier payments list (GET /purchase/payments) sorted by the payment's date (ADR 0089, list sort and filter), oldest first: keyset on (paid_on, id) ASC,
-- the first page included (a bound above or below every row, never a NULL arm). One statement per sort and direction, each
-- served by its own index (idx_purchase_payments_tenant_paid_on). Filters are off at their neutral value and every arm folds under a custom plan (the reader
-- plans custom): no statuses or methods = every one; a NULL paid_from or paid_to = open end;
-- a supplier's, a typed text's are the statements beside this one (ListSupplierPaymentsOfSuppliers, ListSupplierPaymentsMatching: a seek walk per supplier, no Sort of a multi-page set). status is the stored derived status, one of cancelled | applied |
-- unapplied | partly_applied. A cancelled payment stays listed with its cancelled_at (kept with its number, its money no
-- longer counted). The supplier's name is a scalar subquery, one probe of the suppliers' key per page row (a join would let the planner start from the suppliers). EXPLAIN-gated per sort and filter shape (payments_list_explain_integration_test.go).
SELECT p.id, p.number_seq, p.supplier_id,
       (SELECT s.name FROM purchase.suppliers s WHERE s.id = p.supplier_id)::text AS supplier_name,
       p.amount_paise, p.method, p.reference, p.paid_on, p.on_account_paise, p.created_at, p.cancelled_at
FROM   purchase.supplier_payments p
WHERE  p.tenant_id = sqlc.arg('tenant_id')
AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR p.method = ANY(sqlc.arg('methods')::text[]))
AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR p.status = ANY(sqlc.arg('statuses')::text[]))
AND    (sqlc.narg('paid_from')::date IS NULL OR p.paid_on >= sqlc.narg('paid_from')::date)
AND    (sqlc.narg('paid_to')::date IS NULL OR p.paid_on <= sqlc.narg('paid_to')::date)
AND    (p.paid_on, p.id) > (sqlc.arg('cursor_date')::date, sqlc.arg('cursor_id')::uuid)
ORDER  BY p.paid_on, p.id
LIMIT  sqlc.arg('row_limit');

-- name: ListSupplierPaymentsByAmountDesc :many
-- The supplier payments list (GET /purchase/payments) sorted by the payment's amount (ADR 0089, list sort and filter), largest first: keyset on (amount_paise, id) DESC,
-- the first page included (a bound above or below every row, never a NULL arm). One statement per sort and direction, each
-- served by its own index (idx_purchase_payments_tenant_amount). Filters are off at their neutral value and every arm folds under a custom plan (the reader
-- plans custom): no statuses or methods = every one; a NULL paid_from or paid_to = open end;
-- a supplier's, a typed text's are the statements beside this one (ListSupplierPaymentsOfSuppliers, ListSupplierPaymentsMatching: a seek walk per supplier, no Sort of a multi-page set). status is the stored derived status, one of cancelled | applied |
-- unapplied | partly_applied. A cancelled payment stays listed with its cancelled_at (kept with its number, its money no
-- longer counted). The supplier's name is a scalar subquery, one probe of the suppliers' key per page row (a join would let the planner start from the suppliers). EXPLAIN-gated per sort and filter shape (payments_list_explain_integration_test.go).
SELECT p.id, p.number_seq, p.supplier_id,
       (SELECT s.name FROM purchase.suppliers s WHERE s.id = p.supplier_id)::text AS supplier_name,
       p.amount_paise, p.method, p.reference, p.paid_on, p.on_account_paise, p.created_at, p.cancelled_at
FROM   purchase.supplier_payments p
WHERE  p.tenant_id = sqlc.arg('tenant_id')
AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR p.method = ANY(sqlc.arg('methods')::text[]))
AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR p.status = ANY(sqlc.arg('statuses')::text[]))
AND    (sqlc.narg('paid_from')::date IS NULL OR p.paid_on >= sqlc.narg('paid_from')::date)
AND    (sqlc.narg('paid_to')::date IS NULL OR p.paid_on <= sqlc.narg('paid_to')::date)
AND    (p.amount_paise, p.id) < (sqlc.arg('cursor_num')::bigint, sqlc.arg('cursor_id')::uuid)
ORDER  BY p.amount_paise DESC, p.id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ListSupplierPaymentsByAmountAsc :many
-- The supplier payments list (GET /purchase/payments) sorted by the payment's amount (ADR 0089, list sort and filter), smallest first: keyset on (amount_paise, id) ASC,
-- the first page included (a bound above or below every row, never a NULL arm). One statement per sort and direction, each
-- served by its own index (idx_purchase_payments_tenant_amount). Filters are off at their neutral value and every arm folds under a custom plan (the reader
-- plans custom): no statuses or methods = every one; a NULL paid_from or paid_to = open end;
-- a supplier's, a typed text's are the statements beside this one (ListSupplierPaymentsOfSuppliers, ListSupplierPaymentsMatching: a seek walk per supplier, no Sort of a multi-page set). status is the stored derived status, one of cancelled | applied |
-- unapplied | partly_applied. A cancelled payment stays listed with its cancelled_at (kept with its number, its money no
-- longer counted). The supplier's name is a scalar subquery, one probe of the suppliers' key per page row (a join would let the planner start from the suppliers). EXPLAIN-gated per sort and filter shape (payments_list_explain_integration_test.go).
SELECT p.id, p.number_seq, p.supplier_id,
       (SELECT s.name FROM purchase.suppliers s WHERE s.id = p.supplier_id)::text AS supplier_name,
       p.amount_paise, p.method, p.reference, p.paid_on, p.on_account_paise, p.created_at, p.cancelled_at
FROM   purchase.supplier_payments p
WHERE  p.tenant_id = sqlc.arg('tenant_id')
AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR p.method = ANY(sqlc.arg('methods')::text[]))
AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR p.status = ANY(sqlc.arg('statuses')::text[]))
AND    (sqlc.narg('paid_from')::date IS NULL OR p.paid_on >= sqlc.narg('paid_from')::date)
AND    (sqlc.narg('paid_to')::date IS NULL OR p.paid_on <= sqlc.narg('paid_to')::date)
AND    (p.amount_paise, p.id) > (sqlc.arg('cursor_num')::bigint, sqlc.arg('cursor_id')::uuid)
ORDER  BY p.amount_paise, p.id
LIMIT  sqlc.arg('row_limit');

-- name: ListSupplierPaymentsOfSuppliersByDateDesc :many
-- The supplier payments list sorted by the payment's date, newest first, of the suppliers named (supplier_ids: the supplier filter's one): for each supplier its payments walked in the
-- sort's order one seek at a time (a LIMIT 1 read of idx_purchase_payments_supplier_date (tenant, supplier, paid_on, id), the keyset in its Index Cond), at most row_limit steps a supplier; the page is the first
-- row_limit of the walked keys (one sort of at most suppliers x row_limit keys), read by its keys. A LIMIT 1 seek is an index walk at any estimate, so a supplier's
-- history is never read past its page (ADR 0089 sections 6 and 7; ListDebitNotesPageOfSuppliers is the canon). The status, method and date filters are residual of each seek.
-- The supplier's name is a probe of the suppliers' key per page row. EXPLAIN-gated (payments_list_explain_integration_test.go).
WITH RECURSIVE walk AS (
    SELECT x.id, x.paid_on, x.party, 1 AS n
    FROM   (SELECT DISTINCT unnest(sqlc.arg('supplier_ids')::uuid[]) AS party) f
    CROSS  JOIN (SELECT sqlc.arg('cursor_date')::date AS paid_on, sqlc.arg('cursor_id')::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT y.id, y.paid_on, y.supplier_id AS party
             FROM   purchase.supplier_payments y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.supplier_id = f.party
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR y.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR y.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('paid_from')::date IS NULL OR y.paid_on >= sqlc.narg('paid_from')::date)
             AND    (sqlc.narg('paid_to')::date IS NULL OR y.paid_on <= sqlc.narg('paid_to')::date)
             AND    (y.paid_on, y.id) < (c.paid_on, c.id)
             ORDER  BY y.paid_on DESC, y.id DESC
             LIMIT  1) x
    UNION ALL
    SELECT x.id, x.paid_on, x.party, w.n + 1
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT y.id, y.paid_on, y.supplier_id AS party
             FROM   purchase.supplier_payments y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.supplier_id = w.party
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR y.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR y.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('paid_from')::date IS NULL OR y.paid_on >= sqlc.narg('paid_from')::date)
             AND    (sqlc.narg('paid_to')::date IS NULL OR y.paid_on <= sqlc.narg('paid_to')::date)
             AND    (y.paid_on, y.id) < (w.paid_on, w.id)
             ORDER  BY y.paid_on DESC, y.id DESC
             LIMIT  1) x
    WHERE  w.n < sqlc.arg('row_limit')::integer
)
SELECT t.id, t.number_seq, t.supplier_id,
       (SELECT s.name FROM purchase.suppliers s WHERE s.id = t.supplier_id)::text AS supplier_name,
       t.amount_paise, t.method, t.reference, t.paid_on, t.on_account_paise, t.created_at, t.cancelled_at
FROM   (SELECT w.id, w.paid_on FROM walk w ORDER BY w.paid_on DESC, w.id DESC LIMIT sqlc.arg('row_limit')::integer) p
JOIN   purchase.supplier_payments t ON t.tenant_id = sqlc.arg('tenant_id') AND t.id = p.id
ORDER  BY p.paid_on DESC, p.id DESC;

-- name: ListSupplierPaymentsMatchingByDateDesc :many
-- The supplier payments list sorted by the payment's date, newest first, of the payments a typed text matches: those whose number or reference starts with it (read through their key
-- indexes, at most key_limit of each: the reader counts them first and refuses a text that matches more, search_too_broad, so this read never sees a truncated set),
-- and those of the suppliers whose name starts with it (search_supplier_ids, the walk of ListSupplierPaymentsOfSuppliersByDateDesc, the payments already read by key left out).
-- The first row_limit of those in one sort of what the LIMITs bounded, read by key. The supplier filter and the status, method and date filters apply inside the key reads, before their LIMIT (what key_limit and the count bound is what the caller asked for), and are residual of the walks. EXPLAIN-gated.
WITH RECURSIVE walk AS (
    SELECT x.id, x.paid_on, x.party, 1 AS n
    FROM   (SELECT DISTINCT unnest(sqlc.arg('search_supplier_ids')::uuid[]) AS party) f
    CROSS  JOIN (SELECT sqlc.arg('cursor_date')::date AS paid_on, sqlc.arg('cursor_id')::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT y.id, y.paid_on, y.supplier_id AS party
             FROM   purchase.supplier_payments y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.supplier_id = f.party
             AND    NOT (y.number_key >= sqlc.arg('number_prefix')::text AND y.number_key < sqlc.arg('number_prefix')::text || chr(1114111))
             AND    NOT (y.reference <> '' AND y.reference_key >= sqlc.arg('reference_prefix')::text AND y.reference_key < sqlc.arg('reference_prefix')::text || chr(1114111))
             AND    (sqlc.narg('supplier_id')::uuid IS NULL OR y.supplier_id = sqlc.narg('supplier_id'))
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR y.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR y.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('paid_from')::date IS NULL OR y.paid_on >= sqlc.narg('paid_from')::date)
             AND    (sqlc.narg('paid_to')::date IS NULL OR y.paid_on <= sqlc.narg('paid_to')::date)
             AND    (y.paid_on, y.id) < (c.paid_on, c.id)
             ORDER  BY y.paid_on DESC, y.id DESC
             LIMIT  1) x
    UNION ALL
    SELECT x.id, x.paid_on, x.party, w.n + 1
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT y.id, y.paid_on, y.supplier_id AS party
             FROM   purchase.supplier_payments y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.supplier_id = w.party
             AND    NOT (y.number_key >= sqlc.arg('number_prefix')::text AND y.number_key < sqlc.arg('number_prefix')::text || chr(1114111))
             AND    NOT (y.reference <> '' AND y.reference_key >= sqlc.arg('reference_prefix')::text AND y.reference_key < sqlc.arg('reference_prefix')::text || chr(1114111))
             AND    (sqlc.narg('supplier_id')::uuid IS NULL OR y.supplier_id = sqlc.narg('supplier_id'))
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR y.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR y.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('paid_from')::date IS NULL OR y.paid_on >= sqlc.narg('paid_from')::date)
             AND    (sqlc.narg('paid_to')::date IS NULL OR y.paid_on <= sqlc.narg('paid_to')::date)
             AND    (y.paid_on, y.id) < (w.paid_on, w.id)
             ORDER  BY y.paid_on DESC, y.id DESC
             LIMIT  1) x
    WHERE  w.n < sqlc.arg('row_limit')::integer
)
,
keyed AS (
    SELECT h.id, h.paid_on
    FROM   (
             (SELECT n.id FROM (SELECT i.id, i.supplier_id, i.method, i.status, i.paid_on FROM purchase.supplier_payments i
              WHERE  i.tenant_id = sqlc.arg('tenant_id')
              AND    i.number_key >= sqlc.arg('number_prefix')::text AND i.number_key < sqlc.arg('number_prefix')::text || chr(1114111)
              AND    (NOT sqlc.arg('exact_only')::boolean OR i.number_key = sqlc.arg('number_prefix')::text)
              ORDER  BY i.number_key
              LIMIT  sqlc.arg('scan_cap')) n
              WHERE  TRUE
              AND    (sqlc.narg('supplier_id')::uuid IS NULL OR n.supplier_id = sqlc.narg('supplier_id'))
              AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR n.method = ANY(sqlc.arg('methods')::text[]))
              AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR n.status = ANY(sqlc.arg('statuses')::text[]))
              AND    (sqlc.narg('paid_from')::date IS NULL OR n.paid_on >= sqlc.narg('paid_from')::date)
              AND    (sqlc.narg('paid_to')::date IS NULL OR n.paid_on <= sqlc.narg('paid_to')::date)
              LIMIT  sqlc.arg('key_limit'))
             UNION ALL
             (SELECT f.id FROM (SELECT i.id, i.number_key, i.supplier_id, i.method, i.status, i.paid_on FROM purchase.supplier_payments i
              WHERE  i.tenant_id = sqlc.arg('tenant_id')
              AND    i.reference <> '' AND i.reference_key >= sqlc.arg('reference_prefix')::text AND i.reference_key < sqlc.arg('reference_prefix')::text || chr(1114111)
              AND    (NOT sqlc.arg('exact_only')::boolean OR i.reference_key = sqlc.arg('reference_prefix')::text)
              ORDER  BY i.reference_key
              LIMIT  sqlc.arg('scan_cap')) f
              WHERE  NOT (f.number_key >= sqlc.arg('number_prefix')::text AND f.number_key < sqlc.arg('number_prefix')::text || chr(1114111))
              AND    (sqlc.narg('supplier_id')::uuid IS NULL OR f.supplier_id = sqlc.narg('supplier_id'))
              AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR f.method = ANY(sqlc.arg('methods')::text[]))
              AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR f.status = ANY(sqlc.arg('statuses')::text[]))
              AND    (sqlc.narg('paid_from')::date IS NULL OR f.paid_on >= sqlc.narg('paid_from')::date)
              AND    (sqlc.narg('paid_to')::date IS NULL OR f.paid_on <= sqlc.narg('paid_to')::date)
              LIMIT  sqlc.arg('key_limit'))) k
    CROSS  JOIN LATERAL (
             SELECT r.id, r.paid_on
             FROM   purchase.supplier_payments r
             WHERE  r.tenant_id = sqlc.arg('tenant_id') AND r.id = k.id
             AND    (sqlc.narg('supplier_id')::uuid IS NULL OR r.supplier_id = sqlc.narg('supplier_id'))
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR r.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR r.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('paid_from')::date IS NULL OR r.paid_on >= sqlc.narg('paid_from')::date)
             AND    (sqlc.narg('paid_to')::date IS NULL OR r.paid_on <= sqlc.narg('paid_to')::date)
             AND    (r.paid_on, r.id) < (sqlc.arg('cursor_date')::date, sqlc.arg('cursor_id')::uuid)
             LIMIT  1) h
)
SELECT t.id, t.number_seq, t.supplier_id,
       (SELECT s.name FROM purchase.suppliers s WHERE s.id = t.supplier_id)::text AS supplier_name,
       t.amount_paise, t.method, t.reference, t.paid_on, t.on_account_paise, t.created_at, t.cancelled_at
FROM   (SELECT m.id, m.paid_on FROM (SELECT w.id, w.paid_on FROM walk w UNION ALL SELECT kd.id, kd.paid_on FROM keyed kd) m ORDER BY m.paid_on DESC, m.id DESC LIMIT sqlc.arg('row_limit')::integer) p
JOIN   purchase.supplier_payments t ON t.tenant_id = sqlc.arg('tenant_id') AND t.id = p.id
ORDER  BY p.paid_on DESC, p.id DESC;

-- name: ListSupplierPaymentsOfSuppliersByDateAsc :many
-- The supplier payments list sorted by the payment's date, oldest first, of the suppliers named (supplier_ids: the supplier filter's one): for each supplier its payments walked in the
-- sort's order one seek at a time (a LIMIT 1 read of idx_purchase_payments_supplier_date (tenant, supplier, paid_on, id), the keyset in its Index Cond), at most row_limit steps a supplier; the page is the first
-- row_limit of the walked keys (one sort of at most suppliers x row_limit keys), read by its keys. A LIMIT 1 seek is an index walk at any estimate, so a supplier's
-- history is never read past its page (ADR 0089 sections 6 and 7; ListDebitNotesPageOfSuppliers is the canon). The status, method and date filters are residual of each seek.
-- The supplier's name is a probe of the suppliers' key per page row. EXPLAIN-gated (payments_list_explain_integration_test.go).
WITH RECURSIVE walk AS (
    SELECT x.id, x.paid_on, x.party, 1 AS n
    FROM   (SELECT DISTINCT unnest(sqlc.arg('supplier_ids')::uuid[]) AS party) f
    CROSS  JOIN (SELECT sqlc.arg('cursor_date')::date AS paid_on, sqlc.arg('cursor_id')::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT y.id, y.paid_on, y.supplier_id AS party
             FROM   purchase.supplier_payments y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.supplier_id = f.party
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR y.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR y.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('paid_from')::date IS NULL OR y.paid_on >= sqlc.narg('paid_from')::date)
             AND    (sqlc.narg('paid_to')::date IS NULL OR y.paid_on <= sqlc.narg('paid_to')::date)
             AND    (y.paid_on, y.id) > (c.paid_on, c.id)
             ORDER  BY y.paid_on ASC, y.id ASC
             LIMIT  1) x
    UNION ALL
    SELECT x.id, x.paid_on, x.party, w.n + 1
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT y.id, y.paid_on, y.supplier_id AS party
             FROM   purchase.supplier_payments y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.supplier_id = w.party
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR y.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR y.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('paid_from')::date IS NULL OR y.paid_on >= sqlc.narg('paid_from')::date)
             AND    (sqlc.narg('paid_to')::date IS NULL OR y.paid_on <= sqlc.narg('paid_to')::date)
             AND    (y.paid_on, y.id) > (w.paid_on, w.id)
             ORDER  BY y.paid_on ASC, y.id ASC
             LIMIT  1) x
    WHERE  w.n < sqlc.arg('row_limit')::integer
)
SELECT t.id, t.number_seq, t.supplier_id,
       (SELECT s.name FROM purchase.suppliers s WHERE s.id = t.supplier_id)::text AS supplier_name,
       t.amount_paise, t.method, t.reference, t.paid_on, t.on_account_paise, t.created_at, t.cancelled_at
FROM   (SELECT w.id, w.paid_on FROM walk w ORDER BY w.paid_on ASC, w.id ASC LIMIT sqlc.arg('row_limit')::integer) p
JOIN   purchase.supplier_payments t ON t.tenant_id = sqlc.arg('tenant_id') AND t.id = p.id
ORDER  BY p.paid_on ASC, p.id ASC;

-- name: ListSupplierPaymentsMatchingByDateAsc :many
-- The supplier payments list sorted by the payment's date, oldest first, of the payments a typed text matches: those whose number or reference starts with it (read through their key
-- indexes, at most key_limit of each: the reader counts them first and refuses a text that matches more, search_too_broad, so this read never sees a truncated set),
-- and those of the suppliers whose name starts with it (search_supplier_ids, the walk of ListSupplierPaymentsOfSuppliersByDateAsc, the payments already read by key left out).
-- The first row_limit of those in one sort of what the LIMITs bounded, read by key. The supplier filter and the status, method and date filters apply inside the key reads, before their LIMIT (what key_limit and the count bound is what the caller asked for), and are residual of the walks. EXPLAIN-gated.
WITH RECURSIVE walk AS (
    SELECT x.id, x.paid_on, x.party, 1 AS n
    FROM   (SELECT DISTINCT unnest(sqlc.arg('search_supplier_ids')::uuid[]) AS party) f
    CROSS  JOIN (SELECT sqlc.arg('cursor_date')::date AS paid_on, sqlc.arg('cursor_id')::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT y.id, y.paid_on, y.supplier_id AS party
             FROM   purchase.supplier_payments y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.supplier_id = f.party
             AND    NOT (y.number_key >= sqlc.arg('number_prefix')::text AND y.number_key < sqlc.arg('number_prefix')::text || chr(1114111))
             AND    NOT (y.reference <> '' AND y.reference_key >= sqlc.arg('reference_prefix')::text AND y.reference_key < sqlc.arg('reference_prefix')::text || chr(1114111))
             AND    (sqlc.narg('supplier_id')::uuid IS NULL OR y.supplier_id = sqlc.narg('supplier_id'))
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR y.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR y.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('paid_from')::date IS NULL OR y.paid_on >= sqlc.narg('paid_from')::date)
             AND    (sqlc.narg('paid_to')::date IS NULL OR y.paid_on <= sqlc.narg('paid_to')::date)
             AND    (y.paid_on, y.id) > (c.paid_on, c.id)
             ORDER  BY y.paid_on ASC, y.id ASC
             LIMIT  1) x
    UNION ALL
    SELECT x.id, x.paid_on, x.party, w.n + 1
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT y.id, y.paid_on, y.supplier_id AS party
             FROM   purchase.supplier_payments y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.supplier_id = w.party
             AND    NOT (y.number_key >= sqlc.arg('number_prefix')::text AND y.number_key < sqlc.arg('number_prefix')::text || chr(1114111))
             AND    NOT (y.reference <> '' AND y.reference_key >= sqlc.arg('reference_prefix')::text AND y.reference_key < sqlc.arg('reference_prefix')::text || chr(1114111))
             AND    (sqlc.narg('supplier_id')::uuid IS NULL OR y.supplier_id = sqlc.narg('supplier_id'))
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR y.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR y.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('paid_from')::date IS NULL OR y.paid_on >= sqlc.narg('paid_from')::date)
             AND    (sqlc.narg('paid_to')::date IS NULL OR y.paid_on <= sqlc.narg('paid_to')::date)
             AND    (y.paid_on, y.id) > (w.paid_on, w.id)
             ORDER  BY y.paid_on ASC, y.id ASC
             LIMIT  1) x
    WHERE  w.n < sqlc.arg('row_limit')::integer
)
,
keyed AS (
    SELECT h.id, h.paid_on
    FROM   (
             (SELECT n.id FROM (SELECT i.id, i.supplier_id, i.method, i.status, i.paid_on FROM purchase.supplier_payments i
              WHERE  i.tenant_id = sqlc.arg('tenant_id')
              AND    i.number_key >= sqlc.arg('number_prefix')::text AND i.number_key < sqlc.arg('number_prefix')::text || chr(1114111)
              AND    (NOT sqlc.arg('exact_only')::boolean OR i.number_key = sqlc.arg('number_prefix')::text)
              ORDER  BY i.number_key
              LIMIT  sqlc.arg('scan_cap')) n
              WHERE  TRUE
              AND    (sqlc.narg('supplier_id')::uuid IS NULL OR n.supplier_id = sqlc.narg('supplier_id'))
              AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR n.method = ANY(sqlc.arg('methods')::text[]))
              AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR n.status = ANY(sqlc.arg('statuses')::text[]))
              AND    (sqlc.narg('paid_from')::date IS NULL OR n.paid_on >= sqlc.narg('paid_from')::date)
              AND    (sqlc.narg('paid_to')::date IS NULL OR n.paid_on <= sqlc.narg('paid_to')::date)
              LIMIT  sqlc.arg('key_limit'))
             UNION ALL
             (SELECT f.id FROM (SELECT i.id, i.number_key, i.supplier_id, i.method, i.status, i.paid_on FROM purchase.supplier_payments i
              WHERE  i.tenant_id = sqlc.arg('tenant_id')
              AND    i.reference <> '' AND i.reference_key >= sqlc.arg('reference_prefix')::text AND i.reference_key < sqlc.arg('reference_prefix')::text || chr(1114111)
              AND    (NOT sqlc.arg('exact_only')::boolean OR i.reference_key = sqlc.arg('reference_prefix')::text)
              ORDER  BY i.reference_key
              LIMIT  sqlc.arg('scan_cap')) f
              WHERE  NOT (f.number_key >= sqlc.arg('number_prefix')::text AND f.number_key < sqlc.arg('number_prefix')::text || chr(1114111))
              AND    (sqlc.narg('supplier_id')::uuid IS NULL OR f.supplier_id = sqlc.narg('supplier_id'))
              AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR f.method = ANY(sqlc.arg('methods')::text[]))
              AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR f.status = ANY(sqlc.arg('statuses')::text[]))
              AND    (sqlc.narg('paid_from')::date IS NULL OR f.paid_on >= sqlc.narg('paid_from')::date)
              AND    (sqlc.narg('paid_to')::date IS NULL OR f.paid_on <= sqlc.narg('paid_to')::date)
              LIMIT  sqlc.arg('key_limit'))) k
    CROSS  JOIN LATERAL (
             SELECT r.id, r.paid_on
             FROM   purchase.supplier_payments r
             WHERE  r.tenant_id = sqlc.arg('tenant_id') AND r.id = k.id
             AND    (sqlc.narg('supplier_id')::uuid IS NULL OR r.supplier_id = sqlc.narg('supplier_id'))
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR r.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR r.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('paid_from')::date IS NULL OR r.paid_on >= sqlc.narg('paid_from')::date)
             AND    (sqlc.narg('paid_to')::date IS NULL OR r.paid_on <= sqlc.narg('paid_to')::date)
             AND    (r.paid_on, r.id) > (sqlc.arg('cursor_date')::date, sqlc.arg('cursor_id')::uuid)
             LIMIT  1) h
)
SELECT t.id, t.number_seq, t.supplier_id,
       (SELECT s.name FROM purchase.suppliers s WHERE s.id = t.supplier_id)::text AS supplier_name,
       t.amount_paise, t.method, t.reference, t.paid_on, t.on_account_paise, t.created_at, t.cancelled_at
FROM   (SELECT m.id, m.paid_on FROM (SELECT w.id, w.paid_on FROM walk w UNION ALL SELECT kd.id, kd.paid_on FROM keyed kd) m ORDER BY m.paid_on ASC, m.id ASC LIMIT sqlc.arg('row_limit')::integer) p
JOIN   purchase.supplier_payments t ON t.tenant_id = sqlc.arg('tenant_id') AND t.id = p.id
ORDER  BY p.paid_on ASC, p.id ASC;

-- name: ListSupplierPaymentsOfSuppliersByAmountDesc :many
-- The supplier payments list sorted by the payment's amount, largest first, of the suppliers named (supplier_ids: the supplier filter's one): for each supplier its payments walked in the
-- sort's order one seek at a time (a LIMIT 1 read of idx_purchase_payments_supplier_amount (tenant, supplier, amount_paise, id), the keyset in its Index Cond), at most row_limit steps a supplier; the page is the first
-- row_limit of the walked keys (one sort of at most suppliers x row_limit keys), read by its keys. A LIMIT 1 seek is an index walk at any estimate, so a supplier's
-- history is never read past its page (ADR 0089 sections 6 and 7; ListDebitNotesPageOfSuppliers is the canon). The status, method and date filters are residual of each seek.
-- The supplier's name is a probe of the suppliers' key per page row. EXPLAIN-gated (payments_list_explain_integration_test.go).
WITH RECURSIVE walk AS (
    SELECT x.id, x.amount_paise, x.party, 1 AS n
    FROM   (SELECT DISTINCT unnest(sqlc.arg('supplier_ids')::uuid[]) AS party) f
    CROSS  JOIN (SELECT sqlc.arg('cursor_num')::bigint AS amount_paise, sqlc.arg('cursor_id')::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT y.id, y.amount_paise, y.supplier_id AS party
             FROM   purchase.supplier_payments y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.supplier_id = f.party
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR y.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR y.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('paid_from')::date IS NULL OR y.paid_on >= sqlc.narg('paid_from')::date)
             AND    (sqlc.narg('paid_to')::date IS NULL OR y.paid_on <= sqlc.narg('paid_to')::date)
             AND    (y.amount_paise, y.id) < (c.amount_paise, c.id)
             ORDER  BY y.amount_paise DESC, y.id DESC
             LIMIT  1) x
    UNION ALL
    SELECT x.id, x.amount_paise, x.party, w.n + 1
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT y.id, y.amount_paise, y.supplier_id AS party
             FROM   purchase.supplier_payments y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.supplier_id = w.party
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR y.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR y.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('paid_from')::date IS NULL OR y.paid_on >= sqlc.narg('paid_from')::date)
             AND    (sqlc.narg('paid_to')::date IS NULL OR y.paid_on <= sqlc.narg('paid_to')::date)
             AND    (y.amount_paise, y.id) < (w.amount_paise, w.id)
             ORDER  BY y.amount_paise DESC, y.id DESC
             LIMIT  1) x
    WHERE  w.n < sqlc.arg('row_limit')::integer
)
SELECT t.id, t.number_seq, t.supplier_id,
       (SELECT s.name FROM purchase.suppliers s WHERE s.id = t.supplier_id)::text AS supplier_name,
       t.amount_paise, t.method, t.reference, t.paid_on, t.on_account_paise, t.created_at, t.cancelled_at
FROM   (SELECT w.id, w.amount_paise FROM walk w ORDER BY w.amount_paise DESC, w.id DESC LIMIT sqlc.arg('row_limit')::integer) p
JOIN   purchase.supplier_payments t ON t.tenant_id = sqlc.arg('tenant_id') AND t.id = p.id
ORDER  BY p.amount_paise DESC, p.id DESC;

-- name: ListSupplierPaymentsMatchingByAmountDesc :many
-- The supplier payments list sorted by the payment's amount, largest first, of the payments a typed text matches: those whose number or reference starts with it (read through their key
-- indexes, at most key_limit of each: the reader counts them first and refuses a text that matches more, search_too_broad, so this read never sees a truncated set),
-- and those of the suppliers whose name starts with it (search_supplier_ids, the walk of ListSupplierPaymentsOfSuppliersByAmountDesc, the payments already read by key left out).
-- The first row_limit of those in one sort of what the LIMITs bounded, read by key. The supplier filter and the status, method and date filters apply inside the key reads, before their LIMIT (what key_limit and the count bound is what the caller asked for), and are residual of the walks. EXPLAIN-gated.
WITH RECURSIVE walk AS (
    SELECT x.id, x.amount_paise, x.party, 1 AS n
    FROM   (SELECT DISTINCT unnest(sqlc.arg('search_supplier_ids')::uuid[]) AS party) f
    CROSS  JOIN (SELECT sqlc.arg('cursor_num')::bigint AS amount_paise, sqlc.arg('cursor_id')::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT y.id, y.amount_paise, y.supplier_id AS party
             FROM   purchase.supplier_payments y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.supplier_id = f.party
             AND    NOT (y.number_key >= sqlc.arg('number_prefix')::text AND y.number_key < sqlc.arg('number_prefix')::text || chr(1114111))
             AND    NOT (y.reference <> '' AND y.reference_key >= sqlc.arg('reference_prefix')::text AND y.reference_key < sqlc.arg('reference_prefix')::text || chr(1114111))
             AND    (sqlc.narg('supplier_id')::uuid IS NULL OR y.supplier_id = sqlc.narg('supplier_id'))
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR y.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR y.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('paid_from')::date IS NULL OR y.paid_on >= sqlc.narg('paid_from')::date)
             AND    (sqlc.narg('paid_to')::date IS NULL OR y.paid_on <= sqlc.narg('paid_to')::date)
             AND    (y.amount_paise, y.id) < (c.amount_paise, c.id)
             ORDER  BY y.amount_paise DESC, y.id DESC
             LIMIT  1) x
    UNION ALL
    SELECT x.id, x.amount_paise, x.party, w.n + 1
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT y.id, y.amount_paise, y.supplier_id AS party
             FROM   purchase.supplier_payments y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.supplier_id = w.party
             AND    NOT (y.number_key >= sqlc.arg('number_prefix')::text AND y.number_key < sqlc.arg('number_prefix')::text || chr(1114111))
             AND    NOT (y.reference <> '' AND y.reference_key >= sqlc.arg('reference_prefix')::text AND y.reference_key < sqlc.arg('reference_prefix')::text || chr(1114111))
             AND    (sqlc.narg('supplier_id')::uuid IS NULL OR y.supplier_id = sqlc.narg('supplier_id'))
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR y.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR y.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('paid_from')::date IS NULL OR y.paid_on >= sqlc.narg('paid_from')::date)
             AND    (sqlc.narg('paid_to')::date IS NULL OR y.paid_on <= sqlc.narg('paid_to')::date)
             AND    (y.amount_paise, y.id) < (w.amount_paise, w.id)
             ORDER  BY y.amount_paise DESC, y.id DESC
             LIMIT  1) x
    WHERE  w.n < sqlc.arg('row_limit')::integer
)
,
keyed AS (
    SELECT h.id, h.amount_paise
    FROM   (
             (SELECT n.id FROM (SELECT i.id, i.supplier_id, i.method, i.status, i.paid_on FROM purchase.supplier_payments i
              WHERE  i.tenant_id = sqlc.arg('tenant_id')
              AND    i.number_key >= sqlc.arg('number_prefix')::text AND i.number_key < sqlc.arg('number_prefix')::text || chr(1114111)
              AND    (NOT sqlc.arg('exact_only')::boolean OR i.number_key = sqlc.arg('number_prefix')::text)
              ORDER  BY i.number_key
              LIMIT  sqlc.arg('scan_cap')) n
              WHERE  TRUE
              AND    (sqlc.narg('supplier_id')::uuid IS NULL OR n.supplier_id = sqlc.narg('supplier_id'))
              AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR n.method = ANY(sqlc.arg('methods')::text[]))
              AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR n.status = ANY(sqlc.arg('statuses')::text[]))
              AND    (sqlc.narg('paid_from')::date IS NULL OR n.paid_on >= sqlc.narg('paid_from')::date)
              AND    (sqlc.narg('paid_to')::date IS NULL OR n.paid_on <= sqlc.narg('paid_to')::date)
              LIMIT  sqlc.arg('key_limit'))
             UNION ALL
             (SELECT f.id FROM (SELECT i.id, i.number_key, i.supplier_id, i.method, i.status, i.paid_on FROM purchase.supplier_payments i
              WHERE  i.tenant_id = sqlc.arg('tenant_id')
              AND    i.reference <> '' AND i.reference_key >= sqlc.arg('reference_prefix')::text AND i.reference_key < sqlc.arg('reference_prefix')::text || chr(1114111)
              AND    (NOT sqlc.arg('exact_only')::boolean OR i.reference_key = sqlc.arg('reference_prefix')::text)
              ORDER  BY i.reference_key
              LIMIT  sqlc.arg('scan_cap')) f
              WHERE  NOT (f.number_key >= sqlc.arg('number_prefix')::text AND f.number_key < sqlc.arg('number_prefix')::text || chr(1114111))
              AND    (sqlc.narg('supplier_id')::uuid IS NULL OR f.supplier_id = sqlc.narg('supplier_id'))
              AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR f.method = ANY(sqlc.arg('methods')::text[]))
              AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR f.status = ANY(sqlc.arg('statuses')::text[]))
              AND    (sqlc.narg('paid_from')::date IS NULL OR f.paid_on >= sqlc.narg('paid_from')::date)
              AND    (sqlc.narg('paid_to')::date IS NULL OR f.paid_on <= sqlc.narg('paid_to')::date)
              LIMIT  sqlc.arg('key_limit'))) k
    CROSS  JOIN LATERAL (
             SELECT r.id, r.amount_paise
             FROM   purchase.supplier_payments r
             WHERE  r.tenant_id = sqlc.arg('tenant_id') AND r.id = k.id
             AND    (sqlc.narg('supplier_id')::uuid IS NULL OR r.supplier_id = sqlc.narg('supplier_id'))
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR r.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR r.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('paid_from')::date IS NULL OR r.paid_on >= sqlc.narg('paid_from')::date)
             AND    (sqlc.narg('paid_to')::date IS NULL OR r.paid_on <= sqlc.narg('paid_to')::date)
             AND    (r.amount_paise, r.id) < (sqlc.arg('cursor_num')::bigint, sqlc.arg('cursor_id')::uuid)
             LIMIT  1) h
)
SELECT t.id, t.number_seq, t.supplier_id,
       (SELECT s.name FROM purchase.suppliers s WHERE s.id = t.supplier_id)::text AS supplier_name,
       t.amount_paise, t.method, t.reference, t.paid_on, t.on_account_paise, t.created_at, t.cancelled_at
FROM   (SELECT m.id, m.amount_paise FROM (SELECT w.id, w.amount_paise FROM walk w UNION ALL SELECT kd.id, kd.amount_paise FROM keyed kd) m ORDER BY m.amount_paise DESC, m.id DESC LIMIT sqlc.arg('row_limit')::integer) p
JOIN   purchase.supplier_payments t ON t.tenant_id = sqlc.arg('tenant_id') AND t.id = p.id
ORDER  BY p.amount_paise DESC, p.id DESC;

-- name: ListSupplierPaymentsOfSuppliersByAmountAsc :many
-- The supplier payments list sorted by the payment's amount, smallest first, of the suppliers named (supplier_ids: the supplier filter's one): for each supplier its payments walked in the
-- sort's order one seek at a time (a LIMIT 1 read of idx_purchase_payments_supplier_amount (tenant, supplier, amount_paise, id), the keyset in its Index Cond), at most row_limit steps a supplier; the page is the first
-- row_limit of the walked keys (one sort of at most suppliers x row_limit keys), read by its keys. A LIMIT 1 seek is an index walk at any estimate, so a supplier's
-- history is never read past its page (ADR 0089 sections 6 and 7; ListDebitNotesPageOfSuppliers is the canon). The status, method and date filters are residual of each seek.
-- The supplier's name is a probe of the suppliers' key per page row. EXPLAIN-gated (payments_list_explain_integration_test.go).
WITH RECURSIVE walk AS (
    SELECT x.id, x.amount_paise, x.party, 1 AS n
    FROM   (SELECT DISTINCT unnest(sqlc.arg('supplier_ids')::uuid[]) AS party) f
    CROSS  JOIN (SELECT sqlc.arg('cursor_num')::bigint AS amount_paise, sqlc.arg('cursor_id')::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT y.id, y.amount_paise, y.supplier_id AS party
             FROM   purchase.supplier_payments y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.supplier_id = f.party
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR y.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR y.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('paid_from')::date IS NULL OR y.paid_on >= sqlc.narg('paid_from')::date)
             AND    (sqlc.narg('paid_to')::date IS NULL OR y.paid_on <= sqlc.narg('paid_to')::date)
             AND    (y.amount_paise, y.id) > (c.amount_paise, c.id)
             ORDER  BY y.amount_paise ASC, y.id ASC
             LIMIT  1) x
    UNION ALL
    SELECT x.id, x.amount_paise, x.party, w.n + 1
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT y.id, y.amount_paise, y.supplier_id AS party
             FROM   purchase.supplier_payments y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.supplier_id = w.party
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR y.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR y.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('paid_from')::date IS NULL OR y.paid_on >= sqlc.narg('paid_from')::date)
             AND    (sqlc.narg('paid_to')::date IS NULL OR y.paid_on <= sqlc.narg('paid_to')::date)
             AND    (y.amount_paise, y.id) > (w.amount_paise, w.id)
             ORDER  BY y.amount_paise ASC, y.id ASC
             LIMIT  1) x
    WHERE  w.n < sqlc.arg('row_limit')::integer
)
SELECT t.id, t.number_seq, t.supplier_id,
       (SELECT s.name FROM purchase.suppliers s WHERE s.id = t.supplier_id)::text AS supplier_name,
       t.amount_paise, t.method, t.reference, t.paid_on, t.on_account_paise, t.created_at, t.cancelled_at
FROM   (SELECT w.id, w.amount_paise FROM walk w ORDER BY w.amount_paise ASC, w.id ASC LIMIT sqlc.arg('row_limit')::integer) p
JOIN   purchase.supplier_payments t ON t.tenant_id = sqlc.arg('tenant_id') AND t.id = p.id
ORDER  BY p.amount_paise ASC, p.id ASC;

-- name: ListSupplierPaymentsMatchingByAmountAsc :many
-- The supplier payments list sorted by the payment's amount, smallest first, of the payments a typed text matches: those whose number or reference starts with it (read through their key
-- indexes, at most key_limit of each: the reader counts them first and refuses a text that matches more, search_too_broad, so this read never sees a truncated set),
-- and those of the suppliers whose name starts with it (search_supplier_ids, the walk of ListSupplierPaymentsOfSuppliersByAmountAsc, the payments already read by key left out).
-- The first row_limit of those in one sort of what the LIMITs bounded, read by key. The supplier filter and the status, method and date filters apply inside the key reads, before their LIMIT (what key_limit and the count bound is what the caller asked for), and are residual of the walks. EXPLAIN-gated.
WITH RECURSIVE walk AS (
    SELECT x.id, x.amount_paise, x.party, 1 AS n
    FROM   (SELECT DISTINCT unnest(sqlc.arg('search_supplier_ids')::uuid[]) AS party) f
    CROSS  JOIN (SELECT sqlc.arg('cursor_num')::bigint AS amount_paise, sqlc.arg('cursor_id')::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT y.id, y.amount_paise, y.supplier_id AS party
             FROM   purchase.supplier_payments y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.supplier_id = f.party
             AND    NOT (y.number_key >= sqlc.arg('number_prefix')::text AND y.number_key < sqlc.arg('number_prefix')::text || chr(1114111))
             AND    NOT (y.reference <> '' AND y.reference_key >= sqlc.arg('reference_prefix')::text AND y.reference_key < sqlc.arg('reference_prefix')::text || chr(1114111))
             AND    (sqlc.narg('supplier_id')::uuid IS NULL OR y.supplier_id = sqlc.narg('supplier_id'))
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR y.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR y.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('paid_from')::date IS NULL OR y.paid_on >= sqlc.narg('paid_from')::date)
             AND    (sqlc.narg('paid_to')::date IS NULL OR y.paid_on <= sqlc.narg('paid_to')::date)
             AND    (y.amount_paise, y.id) > (c.amount_paise, c.id)
             ORDER  BY y.amount_paise ASC, y.id ASC
             LIMIT  1) x
    UNION ALL
    SELECT x.id, x.amount_paise, x.party, w.n + 1
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT y.id, y.amount_paise, y.supplier_id AS party
             FROM   purchase.supplier_payments y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.supplier_id = w.party
             AND    NOT (y.number_key >= sqlc.arg('number_prefix')::text AND y.number_key < sqlc.arg('number_prefix')::text || chr(1114111))
             AND    NOT (y.reference <> '' AND y.reference_key >= sqlc.arg('reference_prefix')::text AND y.reference_key < sqlc.arg('reference_prefix')::text || chr(1114111))
             AND    (sqlc.narg('supplier_id')::uuid IS NULL OR y.supplier_id = sqlc.narg('supplier_id'))
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR y.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR y.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('paid_from')::date IS NULL OR y.paid_on >= sqlc.narg('paid_from')::date)
             AND    (sqlc.narg('paid_to')::date IS NULL OR y.paid_on <= sqlc.narg('paid_to')::date)
             AND    (y.amount_paise, y.id) > (w.amount_paise, w.id)
             ORDER  BY y.amount_paise ASC, y.id ASC
             LIMIT  1) x
    WHERE  w.n < sqlc.arg('row_limit')::integer
)
,
keyed AS (
    SELECT h.id, h.amount_paise
    FROM   (
             (SELECT n.id FROM (SELECT i.id, i.supplier_id, i.method, i.status, i.paid_on FROM purchase.supplier_payments i
              WHERE  i.tenant_id = sqlc.arg('tenant_id')
              AND    i.number_key >= sqlc.arg('number_prefix')::text AND i.number_key < sqlc.arg('number_prefix')::text || chr(1114111)
              AND    (NOT sqlc.arg('exact_only')::boolean OR i.number_key = sqlc.arg('number_prefix')::text)
              ORDER  BY i.number_key
              LIMIT  sqlc.arg('scan_cap')) n
              WHERE  TRUE
              AND    (sqlc.narg('supplier_id')::uuid IS NULL OR n.supplier_id = sqlc.narg('supplier_id'))
              AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR n.method = ANY(sqlc.arg('methods')::text[]))
              AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR n.status = ANY(sqlc.arg('statuses')::text[]))
              AND    (sqlc.narg('paid_from')::date IS NULL OR n.paid_on >= sqlc.narg('paid_from')::date)
              AND    (sqlc.narg('paid_to')::date IS NULL OR n.paid_on <= sqlc.narg('paid_to')::date)
              LIMIT  sqlc.arg('key_limit'))
             UNION ALL
             (SELECT f.id FROM (SELECT i.id, i.number_key, i.supplier_id, i.method, i.status, i.paid_on FROM purchase.supplier_payments i
              WHERE  i.tenant_id = sqlc.arg('tenant_id')
              AND    i.reference <> '' AND i.reference_key >= sqlc.arg('reference_prefix')::text AND i.reference_key < sqlc.arg('reference_prefix')::text || chr(1114111)
              AND    (NOT sqlc.arg('exact_only')::boolean OR i.reference_key = sqlc.arg('reference_prefix')::text)
              ORDER  BY i.reference_key
              LIMIT  sqlc.arg('scan_cap')) f
              WHERE  NOT (f.number_key >= sqlc.arg('number_prefix')::text AND f.number_key < sqlc.arg('number_prefix')::text || chr(1114111))
              AND    (sqlc.narg('supplier_id')::uuid IS NULL OR f.supplier_id = sqlc.narg('supplier_id'))
              AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR f.method = ANY(sqlc.arg('methods')::text[]))
              AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR f.status = ANY(sqlc.arg('statuses')::text[]))
              AND    (sqlc.narg('paid_from')::date IS NULL OR f.paid_on >= sqlc.narg('paid_from')::date)
              AND    (sqlc.narg('paid_to')::date IS NULL OR f.paid_on <= sqlc.narg('paid_to')::date)
              LIMIT  sqlc.arg('key_limit'))) k
    CROSS  JOIN LATERAL (
             SELECT r.id, r.amount_paise
             FROM   purchase.supplier_payments r
             WHERE  r.tenant_id = sqlc.arg('tenant_id') AND r.id = k.id
             AND    (sqlc.narg('supplier_id')::uuid IS NULL OR r.supplier_id = sqlc.narg('supplier_id'))
             AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR r.method = ANY(sqlc.arg('methods')::text[]))
             AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR r.status = ANY(sqlc.arg('statuses')::text[]))
             AND    (sqlc.narg('paid_from')::date IS NULL OR r.paid_on >= sqlc.narg('paid_from')::date)
             AND    (sqlc.narg('paid_to')::date IS NULL OR r.paid_on <= sqlc.narg('paid_to')::date)
             AND    (r.amount_paise, r.id) > (sqlc.arg('cursor_num')::bigint, sqlc.arg('cursor_id')::uuid)
             LIMIT  1) h
)
SELECT t.id, t.number_seq, t.supplier_id,
       (SELECT s.name FROM purchase.suppliers s WHERE s.id = t.supplier_id)::text AS supplier_name,
       t.amount_paise, t.method, t.reference, t.paid_on, t.on_account_paise, t.created_at, t.cancelled_at
FROM   (SELECT m.id, m.amount_paise FROM (SELECT w.id, w.amount_paise FROM walk w UNION ALL SELECT kd.id, kd.amount_paise FROM keyed kd) m ORDER BY m.amount_paise ASC, m.id ASC LIMIT sqlc.arg('row_limit')::integer) p
JOIN   purchase.supplier_payments t ON t.tenant_id = sqlc.arg('tenant_id') AND t.id = p.id
ORDER  BY p.amount_paise ASC, p.id ASC;


-- name: CountPaymentSearchKeys :one
-- How many payments a typed text matches by their number or their reference, among the ones the read asks for (its supplier, status, method and date filters), counting at most probe_limit of each (the reader asks for one more than the most a search may read, key_limit): the list refuses a text that matches more (search_too_broad), so ListSupplierPaymentsMatching never reads a truncated set.
SELECT count(*)::int AS matches,
       -- the key ranges are read only up to scan_cap rows (residuals apply outside): a range that fills it may hold more matches than were read,
       -- so the count is not complete and the search is too broad whatever it kept
       ((SELECT count(*) FROM (SELECT 1 FROM purchase.supplier_payments c WHERE c.tenant_id = sqlc.arg('tenant_id')
                               AND c.number_key >= sqlc.arg('number_prefix')::text AND c.number_key < sqlc.arg('number_prefix')::text || chr(1114111)
                               AND    (NOT sqlc.arg('exact_only')::boolean OR c.number_key = sqlc.arg('number_prefix')::text)
                               ORDER BY c.number_key LIMIT sqlc.arg('scan_cap')) c1) >= sqlc.arg('scan_cap')
        OR (SELECT count(*) FROM (SELECT 1 FROM purchase.supplier_payments c WHERE c.tenant_id = sqlc.arg('tenant_id')
                                  AND c.reference <> '' AND c.reference_key >= sqlc.arg('reference_prefix')::text AND c.reference_key < sqlc.arg('reference_prefix')::text || chr(1114111)
                                  AND    (NOT sqlc.arg('exact_only')::boolean OR c.reference_key = sqlc.arg('reference_prefix')::text)
                                  ORDER BY c.reference_key LIMIT sqlc.arg('scan_cap')) c2) >= sqlc.arg('scan_cap'))::boolean AS capped
FROM (
    (SELECT n.id FROM (SELECT i.id, i.supplier_id, i.method, i.status, i.paid_on FROM purchase.supplier_payments i
     WHERE  i.tenant_id = sqlc.arg('tenant_id')
     AND    i.number_key >= sqlc.arg('number_prefix')::text AND i.number_key < sqlc.arg('number_prefix')::text || chr(1114111)
     AND    (NOT sqlc.arg('exact_only')::boolean OR i.number_key = sqlc.arg('number_prefix')::text)
     ORDER  BY i.number_key
     LIMIT  sqlc.arg('scan_cap')) n
     WHERE  TRUE
     AND    (sqlc.narg('supplier_id')::uuid IS NULL OR n.supplier_id = sqlc.narg('supplier_id'))
     AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR n.method = ANY(sqlc.arg('methods')::text[]))
     AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR n.status = ANY(sqlc.arg('statuses')::text[]))
     AND    (sqlc.narg('paid_from')::date IS NULL OR n.paid_on >= sqlc.narg('paid_from')::date)
     AND    (sqlc.narg('paid_to')::date IS NULL OR n.paid_on <= sqlc.narg('paid_to')::date)
     LIMIT  sqlc.arg('probe_limit'))
    UNION ALL
    (SELECT f.id FROM (SELECT i.id, i.number_key, i.supplier_id, i.method, i.status, i.paid_on FROM purchase.supplier_payments i
     WHERE  i.tenant_id = sqlc.arg('tenant_id')
     AND    i.reference <> '' AND i.reference_key >= sqlc.arg('reference_prefix')::text AND i.reference_key < sqlc.arg('reference_prefix')::text || chr(1114111)
     AND    (NOT sqlc.arg('exact_only')::boolean OR i.reference_key = sqlc.arg('reference_prefix')::text)
     ORDER  BY i.reference_key
     LIMIT  sqlc.arg('scan_cap')) f
     WHERE  NOT (f.number_key >= sqlc.arg('number_prefix')::text AND f.number_key < sqlc.arg('number_prefix')::text || chr(1114111))
     AND    (sqlc.narg('supplier_id')::uuid IS NULL OR f.supplier_id = sqlc.narg('supplier_id'))
     AND    (cardinality(sqlc.arg('methods')::text[]) = 0 OR f.method = ANY(sqlc.arg('methods')::text[]))
     AND    (cardinality(sqlc.arg('statuses')::text[]) = 0 OR f.status = ANY(sqlc.arg('statuses')::text[]))
     AND    (sqlc.narg('paid_from')::date IS NULL OR f.paid_on >= sqlc.narg('paid_from')::date)
     AND    (sqlc.narg('paid_to')::date IS NULL OR f.paid_on <= sqlc.narg('paid_to')::date)
     LIMIT  sqlc.arg('probe_limit'))) k;

-- name: CashPaidToSupplierOn :one
-- Cash already paid to one supplier on a date (Income Tax Act s.40A(3): above 10,000 rupees a day draws a warning); a cancelled payment's cash does not count.
SELECT (coalesce(sum(amount_paise), 0))::bigint AS cash_paise
FROM   purchase.supplier_payments
WHERE  tenant_id = sqlc.arg('tenant_id')
AND    supplier_id = sqlc.arg('supplier_id')
AND    paid_on = sqlc.arg('paid_on')::date
AND    method = 'cash'
AND    cancelled_at IS NULL;

-- name: ListSupplierCredits :many
-- What stands to the company's credit with one supplier, one row per credit still to apply (apply-credit spec
-- 2026-12-14): its payments' money on account (not cancelled), its opening payables below zero, its issued debit notes
-- that name no bill with credit not yet applied. The same three sets purchase.supplier_on_account_paise sums, each
-- read through its partial index (idx_purchase_payments_supplier_on_account, idx_purchase_opening_payables_supplier_credit,
-- idx_purchase_dn_supplier_unapplied): the live credits only, never the supplier's history. A payment is dated paid_on,
-- an opening payable bill_date; a note by its business day, which the caller reads from created_at (doc_on NULL). In no
-- order: the caller sorts the live set.
SELECT 'payment'::text AS source_kind, p.id AS source_id, p.number_seq, ''::text AS number, p.paid_on AS doc_on, p.created_at,
       p.on_account_paise AS available_paise
FROM   purchase.supplier_payments p
WHERE  p.tenant_id = sqlc.arg('tenant_id') AND p.supplier_id = sqlc.arg('supplier_id') AND p.on_account_paise > 0 AND p.cancelled_at IS NULL
UNION ALL
SELECT 'opening', o.id, 0, o.number, o.bill_date, o.created_at, -o.outstanding_paise
FROM   purchase.opening_payables o
WHERE  o.tenant_id = sqlc.arg('tenant_id') AND o.supplier_id = sqlc.arg('supplier_id') AND o.outstanding_paise < 0
UNION ALL
SELECT 'debit_note', d.id, d.number_seq, '', NULL, d.created_at, d.unapplied_paise
FROM   purchase.debit_notes d
WHERE  d.tenant_id = sqlc.arg('tenant_id') AND d.supplier_id = sqlc.arg('supplier_id') AND d.unapplied_paise > 0;

-- name: InsertDebitNote :exec
INSERT INTO purchase.debit_notes (
    id, tenant_id, number_seq, supplier_id, bill_id, reason, supplier_credit_ref, lines,
    taxable_paise, cgst_paise, sgst_paise, igst_paise, amount_paise, version, created_at, created_by_membership_id,
    status, failure_code, failure_batch_id, failed_at, requested_at, unapplied_paise
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22);

-- name: GetDebitNoteByID :one
SELECT id, tenant_id, number_seq, supplier_id, bill_id, reason, supplier_credit_ref, lines,
       taxable_paise, cgst_paise, sgst_paise, igst_paise, amount_paise, version, created_at, created_by_membership_id,
       status, failure_code, failure_batch_id, failed_at, requested_at, unapplied_paise
FROM   purchase.debit_notes
WHERE  id = $1;

-- name: GetDebitNoteByIDForUpdate :one
SELECT id, tenant_id, number_seq, supplier_id, bill_id, reason, supplier_credit_ref, lines,
       taxable_paise, cgst_paise, sgst_paise, igst_paise, amount_paise, version, created_at, created_by_membership_id,
       status, failure_code, failure_batch_id, failed_at, requested_at, unapplied_paise
FROM   purchase.debit_notes
WHERE  id = $1
FOR UPDATE;

-- name: UpdateDebitNote :exec
-- What moves after a note is issued: the supplier's credit-note number, the saga (status, failure, the request time)
-- and the credit a bill-less issued note still holds to apply (unapplied_paise).
UPDATE purchase.debit_notes SET supplier_credit_ref = $2, version = $3, status = $4, failure_code = $5, failure_batch_id = $6,
       failed_at = $7, requested_at = $8, unapplied_paise = $9
WHERE id = $1;

-- name: ListDebitNotesPage :many
-- The debit-note list of the company, newest first, keyset on (created_at, id) DESC: the page walks
-- idx_purchase_dn_tenant_created (lane PL). number_seq is the search by number (a key probe). One supplier,
-- or the suppliers a search named, read ListDebitNotesPageOfSuppliers.
SELECT d.id, d.number_seq, d.supplier_id, s.name AS supplier_name, d.bill_id, d.reason, d.supplier_credit_ref,
       d.amount_paise, d.created_at, d.status, d.failure_code, d.failure_batch_id, d.failed_at, d.requested_at
FROM   purchase.debit_notes d
JOIN   purchase.suppliers s ON s.id = d.supplier_id
WHERE  d.tenant_id = sqlc.arg('tenant_id')
AND    (sqlc.narg('number_seq')::bigint IS NULL OR d.number_seq = sqlc.narg('number_seq')::bigint)
AND    (d.created_at, d.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY d.created_at DESC, d.id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ListDebitNotesPageOfSuppliers :many
-- ListDebitNotesPage of one supplier (the supplier filter) or of the suppliers a search named (at most
-- query.MaxSearchSuppliers): a recursive walk down each supplier's idx_purchase_dn_tenant_supplier_created,
-- every step a LIMIT 1 seek after the previous row (the first after the cursor), at most a page of steps a
-- supplier; the page is the newest of the walked keys (one sort of at most suppliers x page keys), then read
-- by its keys. Why this shape (lane PL fix round 1, C-1): the planner prices one supplier's rows at its table
-- frequency times the company's share, a few tens for a supplier with pages of them, and then reads them all
-- and sorts them.
-- A LIMIT 1 seek walks: every seek binds the supplier and its bound as parameters of a LATERAL (the
-- cursor behind OFFSET 0), so every supplier shares one parameterised plan, priced at the average
-- supplier's per-seek estimate. That plan is gated at the seed's estimate (1 row a seek) and at a denser
-- seed's (3 to 6 rows, fix round 1d); a higher estimate favours the walk (the LIMIT discounts it).
-- A page never reads the supplier's history.
WITH RECURSIVE walk AS (
    SELECT x.supplier_id AS supplier_id, x.id, x.created_at, 1 AS n
    FROM   (SELECT DISTINCT unnest(sqlc.arg('supplier_ids')::uuid[]) AS supplier_id) f
    CROSS  JOIN (SELECT sqlc.arg('cursor_created_at')::timestamptz AS created_at, sqlc.arg('cursor_id')::uuid AS id OFFSET 0) c
    CROSS  JOIN LATERAL (
             SELECT y.supplier_id, y.id, y.created_at
             FROM   purchase.debit_notes y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.supplier_id = f.supplier_id
             AND    (y.created_at, y.id) < (c.created_at, c.id)
             ORDER  BY y.created_at DESC, y.id DESC
             LIMIT  1) x
    UNION ALL
    SELECT x.supplier_id, x.id, x.created_at, w.n + 1
    FROM   walk w
    CROSS  JOIN LATERAL (
             SELECT y.supplier_id, y.id, y.created_at
             FROM   purchase.debit_notes y
             WHERE  y.tenant_id = sqlc.arg('tenant_id')
             AND    y.supplier_id = w.supplier_id
             AND    (y.created_at, y.id) < (w.created_at, w.id)
             ORDER  BY y.created_at DESC, y.id DESC
             LIMIT  1) x
    WHERE  w.n < sqlc.arg('row_limit')::integer
)
SELECT t.id, t.number_seq, t.supplier_id, s.name AS supplier_name, t.bill_id, t.reason, t.supplier_credit_ref,
       t.amount_paise, t.created_at, t.status, t.failure_code, t.failure_batch_id, t.failed_at, t.requested_at
FROM   (SELECT w.id, w.created_at FROM walk w ORDER BY w.created_at DESC, w.id DESC LIMIT sqlc.arg('row_limit')::integer) p
JOIN   purchase.debit_notes t ON t.id = p.id
JOIN   purchase.suppliers s ON s.id = t.supplier_id
ORDER  BY p.created_at DESC, p.id DESC;

-- name: ListSupplierCreditToApplyOfSuppliers :many
-- What stands to the company's credit with each of the named suppliers (the payables list's page: its distinct
-- suppliers, at most one page of rows): purchase.supplier_on_account_paise, the sum the credits read lists, called once
-- per supplier named (a probe of each supplier's rows through its partial indexes), never once per row of the list.
SELECT u.id::uuid AS supplier_id, purchase.supplier_on_account_paise(sqlc.arg('tenant_id'), u.id)::bigint AS credit_to_apply_paise
FROM   unnest(sqlc.arg('supplier_ids')::uuid[]) AS u(id);
