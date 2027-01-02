-- The purchase registers (ADR 0094 reports). Bills walk (tenant_id, bill_date, id), debit notes
-- (tenant_id, created_at, id), both forward. A document is one row per GST rate, so the keyset is
-- (date or time, id, rate) and the screen and its file read the same statement.

-- name: ListPurchaseRegisterBills :many
SELECT b.id, b.number_seq, b.supplier_id, coalesce(b.supplier->>'name', '')::text AS supplier_name, coalesce(b.supplier->>'gstin', '')::text AS supplier_gstin,
       b.supplier_state, b.invoice_no, b.bill_date, b.itc_eligible,
       (b.review = 'needs_review')::boolean AS held, b.tcs_paise,
       r.rate_bps, r.taxable_paise, r.cgst_paise, r.sgst_paise, r.igst_paise, r.first_row
FROM   purchase.bills b
CROSS  JOIN LATERAL (
       SELECT x.rate::int AS rate_bps, sum(x.taxable)::bigint AS taxable_paise, sum(x.cgst)::bigint AS cgst_paise,
              sum(x.sgst)::bigint AS sgst_paise, sum(x.igst)::bigint AS igst_paise,
              (row_number() OVER (ORDER BY x.rate) = 1)::boolean AS first_row
       FROM (
            SELECT (l.e->>'gst_rate_bps')::int AS rate, (l.e->>'taxable_paise')::bigint AS taxable,
                   (l.e->>'cgst_paise')::bigint AS cgst, (l.e->>'sgst_paise')::bigint AS sgst,
                   (l.e->>'igst_paise')::bigint AS igst
            FROM   jsonb_array_elements(b.lines) AS l(e)
            UNION ALL
            -- a header charge joins its rate's row; an exempt one (no rate) is a rate 0 row
            SELECT coalesce((c.e->>'gst_rate_bps')::int, 0), (c.e->>'amount_paise')::bigint,
                   coalesce((c.e->'tax'->>'cgst_paise')::bigint, 0), coalesce((c.e->'tax'->>'sgst_paise')::bigint, 0),
                   coalesce((c.e->'tax'->>'igst_paise')::bigint, 0)
            FROM   jsonb_array_elements(b.charges) AS c(e)
       ) x
       WHERE  sqlc.narg('rate_bps')::int IS NULL OR x.rate = sqlc.narg('rate_bps')::int
       GROUP  BY x.rate
) r
WHERE  b.tenant_id = sqlc.arg('tenant_id')
AND    b.bill_date <= sqlc.arg('date_to')::date
AND    (b.bill_date, b.id) >= (sqlc.arg('after_date')::date, sqlc.arg('after_id')::uuid)
AND    (b.bill_date > sqlc.arg('after_date')::date OR b.id <> sqlc.arg('after_id')::uuid OR r.rate_bps > sqlc.arg('after_rate')::int)
AND    (sqlc.narg('supplier_id')::uuid IS NULL OR b.supplier_id = sqlc.narg('supplier_id')::uuid)
AND    (sqlc.narg('itc_eligible')::boolean IS NULL OR b.itc_eligible = sqlc.narg('itc_eligible')::boolean)
ORDER  BY b.bill_date, b.id, r.rate_bps
LIMIT  sqlc.arg('row_limit');

-- name: ListPurchaseRegisterCancellations :many
-- A cancelled bill stays above in the period of its bill date; this reverses it in the period it was cancelled.
SELECT b.id, b.number_seq, b.supplier_id, coalesce(b.supplier->>'name', '')::text AS supplier_name, coalesce(b.supplier->>'gstin', '')::text AS supplier_gstin,
       b.supplier_state, b.invoice_no, b.cancelled_at, b.itc_eligible,
       (b.review = 'needs_review')::boolean AS held, b.tcs_paise,
       r.rate_bps, r.taxable_paise, r.cgst_paise, r.sgst_paise, r.igst_paise, r.first_row
FROM   purchase.bills b
CROSS  JOIN LATERAL (
       SELECT x.rate::int AS rate_bps, sum(x.taxable)::bigint AS taxable_paise, sum(x.cgst)::bigint AS cgst_paise,
              sum(x.sgst)::bigint AS sgst_paise, sum(x.igst)::bigint AS igst_paise,
              (row_number() OVER (ORDER BY x.rate) = 1)::boolean AS first_row
       FROM (
            SELECT (l.e->>'gst_rate_bps')::int AS rate, (l.e->>'taxable_paise')::bigint AS taxable,
                   (l.e->>'cgst_paise')::bigint AS cgst, (l.e->>'sgst_paise')::bigint AS sgst,
                   (l.e->>'igst_paise')::bigint AS igst
            FROM   jsonb_array_elements(b.lines) AS l(e)
            UNION ALL
            -- a header charge joins its rate's row; an exempt one (no rate) is a rate 0 row
            SELECT coalesce((c.e->>'gst_rate_bps')::int, 0), (c.e->>'amount_paise')::bigint,
                   coalesce((c.e->'tax'->>'cgst_paise')::bigint, 0), coalesce((c.e->'tax'->>'sgst_paise')::bigint, 0),
                   coalesce((c.e->'tax'->>'igst_paise')::bigint, 0)
            FROM   jsonb_array_elements(b.charges) AS c(e)
       ) x
       WHERE  sqlc.narg('rate_bps')::int IS NULL OR x.rate = sqlc.narg('rate_bps')::int
       GROUP  BY x.rate
) r
WHERE  b.tenant_id = sqlc.arg('tenant_id') AND b.status = 'cancelled'
AND    b.cancelled_at < sqlc.arg('period_end')::timestamptz
AND    (b.cancelled_at, b.id) >= (sqlc.arg('after_at')::timestamptz, sqlc.arg('after_id')::uuid)
AND    (b.cancelled_at > sqlc.arg('after_at')::timestamptz OR b.id <> sqlc.arg('after_id')::uuid OR r.rate_bps > sqlc.arg('after_rate')::int)
AND    (sqlc.narg('supplier_id')::uuid IS NULL OR b.supplier_id = sqlc.narg('supplier_id')::uuid)
AND    (sqlc.narg('itc_eligible')::boolean IS NULL OR b.itc_eligible = sqlc.narg('itc_eligible')::boolean)
ORDER  BY b.cancelled_at, b.id, r.rate_bps
LIMIT  sqlc.arg('row_limit');

-- name: ListPurchaseRegisterNotes :many
-- A note reverses credit on the date and by the tax of the supplier's credit note (GSTR-2B), so it is listed only
-- once that is recorded. It takes its bill's supplier state. A line reverses credit only if its bill, and the bill it drew from, claimed any.
SELECT d.id, d.number_seq, d.supplier_id, coalesce(d.supplier->>'name', '')::text AS supplier_name, coalesce(d.supplier->>'gstin', '')::text AS supplier_gstin,
       coalesce(b.supplier_state, d.supplier->>'state_code', '')::text AS supplier_state, coalesce(b.invoice_no, '')::text AS invoice_no,
       d.supplier_credit_date AS credit_date, r.itc_eligible,
       r.rate_bps, r.taxable_paise, r.cgst_paise, r.sgst_paise, r.igst_paise, r.itc_cgst_paise, r.itc_sgst_paise, r.itc_igst_paise
FROM   purchase.debit_notes d
LEFT   JOIN purchase.bills b ON b.tenant_id = d.tenant_id AND b.id = d.bill_id
CROSS  JOIN LATERAL (
       SELECT (l.e->>'gst_rate_bps')::int AS rate_bps, sum((l.e->>'taxable_paise')::bigint)::bigint AS taxable_paise,
              sum((l.e->>'cgst_paise')::bigint)::bigint AS cgst_paise, sum((l.e->>'sgst_paise')::bigint)::bigint AS sgst_paise,
              sum((l.e->>'igst_paise')::bigint)::bigint AS igst_paise,
              coalesce(sum((l.e->>'cgst_paise')::bigint) FILTER (WHERE x.eligible), 0)::bigint AS itc_cgst_paise,
              coalesce(sum((l.e->>'sgst_paise')::bigint) FILTER (WHERE x.eligible), 0)::bigint AS itc_sgst_paise,
              coalesce(sum((l.e->>'igst_paise')::bigint) FILTER (WHERE x.eligible), 0)::bigint AS itc_igst_paise,
              bool_or(x.eligible)::boolean AS itc_eligible
       FROM   jsonb_array_elements(d.supplier_credit_tax) AS l(e)
       CROSS  JOIN LATERAL (
              SELECT coalesce(b.itc_eligible, true) AND NOT coalesce((l.e->>'itc_ineligible')::boolean, false) AS eligible
       ) x
       WHERE  (sqlc.narg('rate_bps')::int IS NULL OR (l.e->>'gst_rate_bps')::int = sqlc.narg('rate_bps')::int)
       AND    (sqlc.narg('itc_eligible')::boolean IS NULL OR x.eligible = sqlc.narg('itc_eligible')::boolean)
       GROUP  BY 1
) r
WHERE  d.tenant_id = sqlc.arg('tenant_id') AND d.status IN ('issued', 'cancelled') AND d.supplier_credit_date IS NOT NULL
AND    d.supplier_credit_date <= sqlc.arg('date_to')::date
AND    (d.supplier_credit_date, d.id) >= (sqlc.arg('after_date')::date, sqlc.arg('after_id')::uuid)
AND    (d.supplier_credit_date > sqlc.arg('after_date')::date OR d.id <> sqlc.arg('after_id')::uuid OR r.rate_bps > sqlc.arg('after_rate')::int)
AND    (sqlc.narg('supplier_id')::uuid IS NULL OR d.supplier_id = sqlc.narg('supplier_id')::uuid)
ORDER  BY d.supplier_credit_date, d.id, r.rate_bps
LIMIT  sqlc.arg('row_limit');

-- name: ListPurchaseRegisterNoteCancellations :many
-- A cancelled note stays above in the period it was raised; this reverses it in the period it was cancelled.
SELECT d.id, d.number_seq, d.supplier_id, coalesce(d.supplier->>'name', '')::text AS supplier_name, coalesce(d.supplier->>'gstin', '')::text AS supplier_gstin,
       coalesce(b.supplier_state, d.supplier->>'state_code', '')::text AS supplier_state, coalesce(b.invoice_no, '')::text AS invoice_no,
       d.cancelled_at, r.itc_eligible,
       r.rate_bps, r.taxable_paise, r.cgst_paise, r.sgst_paise, r.igst_paise, r.itc_cgst_paise, r.itc_sgst_paise, r.itc_igst_paise
FROM   purchase.debit_notes d
LEFT   JOIN purchase.bills b ON b.tenant_id = d.tenant_id AND b.id = d.bill_id
CROSS  JOIN LATERAL (
       SELECT (l.e->>'gst_rate_bps')::int AS rate_bps, sum((l.e->>'taxable_paise')::bigint)::bigint AS taxable_paise,
              sum((l.e->>'cgst_paise')::bigint)::bigint AS cgst_paise, sum((l.e->>'sgst_paise')::bigint)::bigint AS sgst_paise,
              sum((l.e->>'igst_paise')::bigint)::bigint AS igst_paise,
              coalesce(sum((l.e->>'cgst_paise')::bigint) FILTER (WHERE x.eligible), 0)::bigint AS itc_cgst_paise,
              coalesce(sum((l.e->>'sgst_paise')::bigint) FILTER (WHERE x.eligible), 0)::bigint AS itc_sgst_paise,
              coalesce(sum((l.e->>'igst_paise')::bigint) FILTER (WHERE x.eligible), 0)::bigint AS itc_igst_paise,
              bool_or(x.eligible)::boolean AS itc_eligible
       FROM   jsonb_array_elements(d.supplier_credit_tax) AS l(e)
       CROSS  JOIN LATERAL (
              SELECT coalesce(b.itc_eligible, true) AND NOT coalesce((l.e->>'itc_ineligible')::boolean, false) AS eligible
       ) x
       WHERE  (sqlc.narg('rate_bps')::int IS NULL OR (l.e->>'gst_rate_bps')::int = sqlc.narg('rate_bps')::int)
       AND    (sqlc.narg('itc_eligible')::boolean IS NULL OR x.eligible = sqlc.narg('itc_eligible')::boolean)
       GROUP  BY 1
) r
WHERE  d.tenant_id = sqlc.arg('tenant_id') AND d.status = 'cancelled' AND d.supplier_credit_date IS NOT NULL
AND    d.cancelled_at < sqlc.arg('period_end')::timestamptz
AND    (d.cancelled_at, d.id) >= (sqlc.arg('after_at')::timestamptz, sqlc.arg('after_id')::uuid)
AND    (d.cancelled_at > sqlc.arg('after_at')::timestamptz OR d.id <> sqlc.arg('after_id')::uuid OR r.rate_bps > sqlc.arg('after_rate')::int)
AND    (sqlc.narg('supplier_id')::uuid IS NULL OR d.supplier_id = sqlc.narg('supplier_id')::uuid)
ORDER  BY d.cancelled_at, d.id, r.rate_bps
LIMIT  sqlc.arg('row_limit');

-- name: CountPurchaseRegisterCapped :one
SELECT (SELECT count(*) FROM (
            SELECT 1 FROM purchase.bills b
            CROSS  JOIN LATERAL (
                   SELECT x.rate
                   FROM (
                        SELECT (l.e->>'gst_rate_bps')::int AS rate FROM jsonb_array_elements(b.lines) AS l(e)
                        UNION ALL
                        SELECT coalesce((c.e->>'gst_rate_bps')::int, 0) FROM jsonb_array_elements(b.charges) AS c(e)
                   ) x
                   WHERE  sqlc.narg('rate_bps')::int IS NULL OR x.rate = sqlc.narg('rate_bps')::int
                   GROUP  BY x.rate
            ) r
            WHERE  sqlc.arg('with_bills')::boolean AND b.tenant_id = sqlc.arg('tenant_id')
            AND    b.bill_date >= sqlc.arg('date_from')::date AND b.bill_date <= sqlc.arg('date_to')::date
            AND    (sqlc.narg('supplier_id')::uuid IS NULL OR b.supplier_id = sqlc.narg('supplier_id')::uuid)
            AND    (sqlc.narg('itc_eligible')::boolean IS NULL OR b.itc_eligible = sqlc.narg('itc_eligible')::boolean)
            LIMIT  sqlc.arg('row_cap')) bills)
     + (SELECT count(*) FROM (
            SELECT 1 FROM purchase.bills b
            CROSS  JOIN LATERAL (
                   SELECT x.rate
                   FROM (
                        SELECT (l.e->>'gst_rate_bps')::int AS rate FROM jsonb_array_elements(b.lines) AS l(e)
                        UNION ALL
                        SELECT coalesce((c.e->>'gst_rate_bps')::int, 0) FROM jsonb_array_elements(b.charges) AS c(e)
                   ) x
                   WHERE  sqlc.narg('rate_bps')::int IS NULL OR x.rate = sqlc.narg('rate_bps')::int
                   GROUP  BY x.rate
            ) r
            WHERE  sqlc.arg('with_bills')::boolean AND b.tenant_id = sqlc.arg('tenant_id') AND b.status = 'cancelled'
            AND    b.cancelled_at >= sqlc.arg('period_start')::timestamptz AND b.cancelled_at < sqlc.arg('period_end')::timestamptz
            AND    (sqlc.narg('supplier_id')::uuid IS NULL OR b.supplier_id = sqlc.narg('supplier_id')::uuid)
            AND    (sqlc.narg('itc_eligible')::boolean IS NULL OR b.itc_eligible = sqlc.narg('itc_eligible')::boolean)
            LIMIT  sqlc.arg('row_cap')) cancellations)
     + (SELECT count(*) FROM (
            SELECT 1 FROM purchase.debit_notes d
            LEFT   JOIN purchase.bills b ON b.tenant_id = d.tenant_id AND b.id = d.bill_id
            CROSS  JOIN LATERAL (
                   SELECT (l.e->>'gst_rate_bps')::int AS rate
                   FROM   jsonb_array_elements(d.supplier_credit_tax) AS l(e)
                   WHERE  (sqlc.narg('rate_bps')::int IS NULL OR (l.e->>'gst_rate_bps')::int = sqlc.narg('rate_bps')::int)
                   AND    (sqlc.narg('itc_eligible')::boolean IS NULL OR
                           (coalesce(b.itc_eligible, true) AND NOT coalesce((l.e->>'itc_ineligible')::boolean, false)) = sqlc.narg('itc_eligible')::boolean)
                   GROUP  BY 1
            ) r
            WHERE  sqlc.arg('with_notes')::boolean AND d.tenant_id = sqlc.arg('tenant_id') AND d.status IN ('issued', 'cancelled') AND d.supplier_credit_date IS NOT NULL
            AND    d.supplier_credit_date >= sqlc.arg('date_from')::date AND d.supplier_credit_date <= sqlc.arg('date_to')::date
            AND    (sqlc.narg('supplier_id')::uuid IS NULL OR d.supplier_id = sqlc.narg('supplier_id')::uuid)
            LIMIT  sqlc.arg('row_cap')) notes)
     + (SELECT count(*) FROM (
            SELECT 1 FROM purchase.debit_notes d
            LEFT   JOIN purchase.bills b ON b.tenant_id = d.tenant_id AND b.id = d.bill_id
            CROSS  JOIN LATERAL (
                   SELECT (l.e->>'gst_rate_bps')::int AS rate
                   FROM   jsonb_array_elements(d.supplier_credit_tax) AS l(e)
                   WHERE  (sqlc.narg('rate_bps')::int IS NULL OR (l.e->>'gst_rate_bps')::int = sqlc.narg('rate_bps')::int)
                   AND    (sqlc.narg('itc_eligible')::boolean IS NULL OR
                           (coalesce(b.itc_eligible, true) AND NOT coalesce((l.e->>'itc_ineligible')::boolean, false)) = sqlc.narg('itc_eligible')::boolean)
                   GROUP  BY 1
            ) r
            WHERE  sqlc.arg('with_notes')::boolean AND d.tenant_id = sqlc.arg('tenant_id') AND d.status = 'cancelled' AND d.supplier_credit_date IS NOT NULL
            AND    d.cancelled_at >= sqlc.arg('period_start')::timestamptz AND d.cancelled_at < sqlc.arg('period_end')::timestamptz
            AND    (sqlc.narg('supplier_id')::uuid IS NULL OR d.supplier_id = sqlc.narg('supplier_id')::uuid)
            LIMIT  sqlc.arg('row_cap')) note_cancellations) AS total;

-- name: ListPurchaseLines :many
-- Rule 65: one row per line of a live bill, with the batch of its receipt line and the supplier's licence.
-- shortcut: free quantity belongs to the receipt line, so a line billed in parts shows it on each bill.
SELECT b.id, b.bill_date, b.invoice_no, coalesce(b.supplier->>'name', '')::text AS supplier_name, coalesce(b.supplier->>'drug_licence', '')::text AS drug_licence,
       l.n::int AS line_no, coalesce(l.e->>'description', '')::text AS description, coalesce(l.e->>'hsn', '')::text AS hsn,
       (l.e->>'qty')::bigint AS qty, (l.e->>'rate_paise')::bigint AS rate_paise, (l.e->>'taxable_paise')::bigint AS taxable_paise,
       ((l.e->>'cgst_paise')::bigint + (l.e->>'sgst_paise')::bigint + (l.e->>'igst_paise')::bigint)::bigint AS tax_paise,
       coalesce(x.e->>'batch_number', '')::text AS batch_number, coalesce(x.e->>'mfg_date', '')::text AS mfg_date,
       coalesce(x.e->>'expiry_date', '')::text AS expiry_date, coalesce((x.e->>'free_qty')::bigint, 0)::bigint AS free_qty
FROM   purchase.bills b
CROSS  JOIN LATERAL jsonb_array_elements(b.lines) WITH ORDINALITY AS l(e, n)
LEFT   JOIN purchase.goods_receipts g ON g.tenant_id = b.tenant_id AND g.id = (l.e->>'grn_id')::uuid
LEFT   JOIN LATERAL (
       SELECT y.e FROM jsonb_array_elements(g.lines) AS y(e) WHERE (y.e->>'line_no')::int = (l.e->>'grn_line_no')::int
) x ON true
WHERE  b.tenant_id = sqlc.arg('tenant_id') AND b.status = 'live'
AND    b.bill_date <= sqlc.arg('date_to')::date
AND    (b.bill_date, b.id) >= (sqlc.arg('after_date')::date, sqlc.arg('after_id')::uuid)
AND    (b.bill_date > sqlc.arg('after_date')::date OR b.id <> sqlc.arg('after_id')::uuid OR l.n > sqlc.arg('after_line')::int)
AND    (sqlc.narg('supplier_id')::uuid IS NULL OR b.supplier_id = sqlc.narg('supplier_id')::uuid)
AND    (sqlc.arg('item_kind')::text = '' OR l.e->>'kind' = sqlc.arg('item_kind')::text)
ORDER  BY b.bill_date, b.id, l.n
LIMIT  sqlc.arg('row_limit');

-- name: CountPurchaseLinesCapped :one
SELECT count(*) FROM (
    SELECT 1 FROM purchase.bills b
    CROSS  JOIN LATERAL jsonb_array_elements(b.lines) AS l(e)
    WHERE  b.tenant_id = sqlc.arg('tenant_id') AND b.status = 'live'
    AND    b.bill_date >= sqlc.arg('date_from')::date AND b.bill_date <= sqlc.arg('date_to')::date
    AND    (sqlc.narg('supplier_id')::uuid IS NULL OR b.supplier_id = sqlc.narg('supplier_id')::uuid)
    AND    (sqlc.arg('item_kind')::text = '' OR l.e->>'kind' = sqlc.arg('item_kind')::text)
    LIMIT  sqlc.arg('row_cap')) lines;

-- name: ListMSMEOutstanding :many
-- Unpaid bills and opening bills of micro and small suppliers, the earliest MSME due date first. MSMED Act:
-- 15 days without an agreed term, never more than 45 days. Served by the payables' partial indexes.
SELECT x.id, x.kind, x.supplier_id, s.name AS supplier_name, s.msme_category, s.msme_udyam, x.number_seq, x.number,
       x.bill_date, x.due_on, x.outstanding_paise,
       (x.bill_date + CASE WHEN x.due_on <= x.bill_date THEN 15 ELSE LEAST(x.due_on - x.bill_date, 45) END)::date AS msme_due
FROM  (SELECT b.id, 'bill'::text AS kind, b.supplier_id, b.number_seq, ''::text AS number, b.bill_date, b.due_on, b.outstanding_paise
       FROM   purchase.bills b
       WHERE  b.tenant_id = sqlc.arg('tenant_id') AND b.status = 'live' AND b.outstanding_paise > 0
       UNION ALL
       SELECT o.id, 'opening'::text, o.supplier_id, 0::bigint, o.number, o.bill_date, o.due_on, o.outstanding_paise
       FROM   purchase.opening_payables o
       WHERE  o.tenant_id = sqlc.arg('tenant_id') AND o.outstanding_paise > 0) x
JOIN   purchase.suppliers s ON s.tenant_id = sqlc.arg('tenant_id') AND s.id = x.supplier_id
WHERE  s.msme_category IN ('micro','small')
AND    x.bill_date <= sqlc.arg('date_to')::date
AND    (sqlc.narg('supplier_id')::uuid IS NULL OR x.supplier_id = sqlc.narg('supplier_id')::uuid)
AND    (sqlc.arg('category')::text = '' OR s.msme_category = sqlc.arg('category')::text)
AND    (sqlc.narg('due_before')::date IS NULL
        OR x.bill_date + CASE WHEN x.due_on <= x.bill_date THEN 15 ELSE LEAST(x.due_on - x.bill_date, 45) END < sqlc.narg('due_before')::date)
ORDER  BY msme_due, x.bill_date, x.id
LIMIT  sqlc.arg('row_limit');
