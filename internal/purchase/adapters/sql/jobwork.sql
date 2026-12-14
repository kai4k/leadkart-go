-- Purchase module — job-work challans, balances with the job worker, and the ITC-04 reads.

-- name: InsertJobworkChallan :exec
INSERT INTO purchase.jobwork_challans (
    id, tenant_id, number_seq, job_worker_id, challan_date, purpose, state, lines, receipts, total_value_paise,
    version, created_at, updated_at, created_by_membership_id
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14);

-- name: GetJobworkChallanByID :one
SELECT id, tenant_id, number_seq, job_worker_id, challan_date, purpose, state, lines, receipts, total_value_paise,
       version, created_at, updated_at, created_by_membership_id
FROM   purchase.jobwork_challans
WHERE  id = $1;

-- name: GetJobworkChallanByIDForUpdate :one
SELECT id, tenant_id, number_seq, job_worker_id, challan_date, purpose, state, lines, receipts, total_value_paise,
       version, created_at, updated_at, created_by_membership_id
FROM   purchase.jobwork_challans
WHERE  id = $1
FOR UPDATE;

-- name: UpdateJobworkChallan :exec
UPDATE purchase.jobwork_challans SET state = $2, lines = $3, receipts = $4, version = $5, updated_at = $6
WHERE id = $1;

-- name: ListJobworkChallansPage :many
-- The challan list, newest first, keyset on (created_at, id) DESC. open_only = true lists the challans
-- that still have material with the job worker. job_worker_id NULL = every job worker. number_seq is the
-- search by number (a key probe); a search that names two or more job workers reads
-- ListJobworkChallansPageOfSuppliers. The reader plans it with its values (readList), so the optional
-- filters fold away and each walks its own index to the page (lane PL): the company
-- idx_purchase_jw_tenant_created, the open challans idx_purchase_jw_open_created, a job worker
-- idx_purchase_jw_tenant_worker_created, a job worker's open challans idx_purchase_jw_worker_open_created.
SELECT c.id, c.number_seq, c.job_worker_id, s.name AS job_worker_name, c.challan_date, c.state, c.total_value_paise, c.created_at
FROM   purchase.jobwork_challans c
JOIN   purchase.suppliers s ON s.id = c.job_worker_id
WHERE  c.tenant_id = sqlc.arg('tenant_id')
AND    (NOT sqlc.arg('open_only')::boolean OR c.state = 'open')
AND    (sqlc.narg('job_worker_id')::uuid IS NULL OR c.job_worker_id = sqlc.narg('job_worker_id')::uuid)
AND    (sqlc.narg('number_seq')::bigint IS NULL OR c.number_seq = sqlc.narg('number_seq')::bigint)
AND    (c.created_at, c.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
ORDER  BY c.created_at DESC, c.id DESC
LIMIT  sqlc.arg('row_limit');

-- name: ListJobworkChallansPageOfSuppliers :many
-- ListJobworkChallansPage for the job workers a search named (two or more, at most
-- query.MaxSearchSuppliers): each one's challans walk idx_purchase_jw_tenant_worker_created (open only:
-- idx_purchase_jw_worker_open_created) to a page (a LATERAL with LIMIT), and the page is the newest of those,
-- one sort of at most (job workers x page) rows: never their whole history (lane PL).
SELECT c.id, c.number_seq, c.job_worker_id, s.name AS job_worker_name, c.challan_date, c.state, c.total_value_paise, c.created_at
FROM   (SELECT DISTINCT unnest(sqlc.arg('supplier_ids')::uuid[]) AS supplier_id) f
CROSS  JOIN LATERAL (
         SELECT x.id, x.number_seq, x.job_worker_id, x.challan_date, x.state, x.total_value_paise, x.created_at
         FROM   purchase.jobwork_challans x
         WHERE  x.tenant_id = sqlc.arg('tenant_id')
         AND    x.job_worker_id = f.supplier_id
         AND    (NOT sqlc.arg('open_only')::boolean OR x.state = 'open')
         AND    (x.created_at, x.id) < (sqlc.arg('cursor_created_at')::timestamptz, sqlc.arg('cursor_id')::uuid)
         ORDER  BY x.created_at DESC, x.id DESC
         LIMIT  sqlc.arg('row_limit')) c
JOIN   purchase.suppliers s ON s.id = c.job_worker_id
ORDER  BY c.created_at DESC, c.id DESC
LIMIT  sqlc.arg('row_limit');

-- name: JobworkBalances :many
-- What is with each job worker, per material: sent, returned, consumed and the balance, over the open
-- challans only (a closed challan has no balance). One row per (job worker, material).
SELECT t.job_worker_id, t.job_worker_name, t.material_id, max(t.description)::text AS description,
       max(t.uqc)::text AS uqc,
       (sum(t.qty_sent))::bigint AS qty_sent, (sum(t.qty_returned))::bigint AS qty_returned,
       (sum(t.qty_consumed))::bigint AS qty_consumed,
       (sum(t.qty_sent - t.qty_returned - t.qty_consumed))::bigint AS balance,
       (min(t.challan_date) FILTER (WHERE t.qty_sent - t.qty_returned - t.qty_consumed > 0))::date AS oldest_challan_date
FROM (
    SELECT c.job_worker_id, s.name AS job_worker_name, c.challan_date,
           (l.e ->> 'material_id')::uuid AS material_id, (l.e ->> 'description')::text AS description,
           (l.e ->> 'uqc')::text AS uqc, (l.e ->> 'qty_sent')::bigint AS qty_sent,
           (l.e ->> 'qty_returned')::bigint AS qty_returned, (l.e ->> 'qty_consumed')::bigint AS qty_consumed
    FROM   purchase.jobwork_challans c
    JOIN   purchase.suppliers s ON s.id = c.job_worker_id
    CROSS  JOIN LATERAL jsonb_array_elements(c.lines) AS l(e)
    WHERE  c.tenant_id = sqlc.arg('tenant_id')
    AND    c.state = 'open'
    AND    (sqlc.narg('job_worker_id')::uuid IS NULL OR c.job_worker_id = sqlc.narg('job_worker_id')::uuid)
) AS t
GROUP  BY t.job_worker_id, t.job_worker_name, t.material_id
HAVING sum(t.qty_sent - t.qty_returned - t.qty_consumed) > 0
ORDER  BY t.job_worker_name, description
LIMIT  sqlc.arg('row_limit');

-- name: Itc04Sent :many
-- ITC-04 table 4: goods sent to a job worker in the period, one row per challan line, with the GST rate and
-- the type of goods stamped from the material master. Bounded by row_limit (the caller asks one more row than
-- it will export and refuses a period that does not fit: never a silent cut).
SELECT c.id, c.number_seq, c.challan_date, c.job_worker_id, s.name AS job_worker_name, s.gstin AS job_worker_gstin,
       s.state_code AS job_worker_state,
       (l.e ->> 'line_no')::integer AS line_no, (l.e ->> 'description')::text AS description,
       (l.e ->> 'hsn')::text AS hsn, (l.e ->> 'uqc')::text AS uqc,
       (coalesce(l.e ->> 'gst_rate_bps', '0'))::integer AS gst_rate_bps,
       (coalesce(l.e ->> 'goods_type', 'inputs'))::text AS goods_type,
       (l.e ->> 'qty_sent')::bigint AS qty_sent, (l.e ->> 'value_paise')::bigint AS value_paise
FROM   purchase.jobwork_challans c
JOIN   purchase.suppliers s ON s.id = c.job_worker_id
CROSS  JOIN LATERAL jsonb_array_elements(c.lines) AS l(e)
WHERE  c.tenant_id = sqlc.arg('tenant_id')
AND    c.challan_date BETWEEN sqlc.arg('from_date')::date AND sqlc.arg('to_date')::date
ORDER  BY c.challan_date, c.number_seq, line_no
LIMIT  sqlc.arg('row_limit');

-- name: Itc04ReceivedRows :many
-- ITC-04 table 5A: what came back in the period, one row per receipt line, with the original challan, the
-- job worker's challan and date, the nature of the job work and the losses. Only challans that can hold
-- such a receipt are expanded: issued by the period's end (challan_date <= to, idx_purchase_jw_tenant_date)
-- and changed since the day before its start (a receipt is recorded on or after the day it came back).
SELECT x.id, x.number_seq, x.challan_date, x.job_worker_id, x.job_worker_name, x.job_worker_gstin, x.job_worker_state,
       x.receipt_no, x.received_on, x.challan_ref, x.jw_challan_date, x.nature_of_job_work,
       x.line_no, x.description, x.hsn, x.uqc, x.qty_returned, x.qty_consumed, x.qty_lost
FROM (
    SELECT c.id, c.number_seq, c.challan_date, c.job_worker_id, s.name AS job_worker_name, s.gstin AS job_worker_gstin,
           s.state_code AS job_worker_state,
           (r.e ->> 'receipt_no')::integer AS receipt_no, (r.e ->> 'received_on')::timestamptz AS received_on,
           (r.e ->> 'challan_ref')::text AS challan_ref,
           (coalesce(r.e ->> 'challan_date', r.e ->> 'received_on'))::timestamptz AS jw_challan_date,
           (coalesce(r.e ->> 'nature_of_job_work', ''))::text AS nature_of_job_work,
           (rl.e ->> 'line_no')::integer AS line_no,
           (cl.e ->> 'description')::text AS description, (cl.e ->> 'hsn')::text AS hsn, (cl.e ->> 'uqc')::text AS uqc,
           (rl.e ->> 'qty_returned')::bigint AS qty_returned, (rl.e ->> 'qty_consumed')::bigint AS qty_consumed,
           (coalesce(rl.e ->> 'qty_lost', '0'))::bigint AS qty_lost
    FROM   purchase.jobwork_challans c
    JOIN   purchase.suppliers s ON s.id = c.job_worker_id
    CROSS  JOIN LATERAL jsonb_array_elements(c.receipts) AS r(e)
    CROSS  JOIN LATERAL jsonb_array_elements(r.e -> 'lines') AS rl(e)
    JOIN   LATERAL jsonb_array_elements(c.lines) AS cl(e) ON (cl.e ->> 'line_no') = (rl.e ->> 'line_no')
    WHERE  c.tenant_id = sqlc.arg('tenant_id')
    AND    c.challan_date <= sqlc.arg('to_date')::date
    AND    c.updated_at >= (sqlc.arg('from_date')::date - 1)::timestamptz
) AS x
WHERE  x.received_on::date BETWEEN sqlc.arg('from_date')::date AND sqlc.arg('to_date')::date
ORDER  BY x.received_on, x.number_seq, x.line_no
LIMIT  sqlc.arg('row_limit');
