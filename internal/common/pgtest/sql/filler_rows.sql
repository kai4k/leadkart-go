-- The tenant tail copy (filler_rows.go). lk_ph_name is the table, lk_ph_columns and lk_ph_values the column list and value list ListTailColumns
-- builds from the catalogue; pgtest swaps them in at the driver (ident.go).

-- name: ListTailColumns :one
SELECT string_agg(quote_ident(a.attname), ', ' ORDER BY a.attnum)::text AS columns,
       string_agg(CASE
                    WHEN a.attname = 'tenant_id' THEN 'md5(kk.seed::text || kk.k)::uuid'
                    WHEN a.atttypid = 'uuid'::regtype THEN format('md5(kk.seed::text || kk.k || ''-'' || s.%s::text)::uuid', quote_ident(a.attname))
                    ELSE format('s.%s', quote_ident(a.attname))
                  END, ', ' ORDER BY a.attnum)::text AS vals
FROM   pg_attribute a
LEFT   JOIN pg_attrdef d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
WHERE  a.attrelid = CAST(@relation::text AS regclass) AND a.attnum > 0 AND NOT a.attisdropped
AND    a.attgenerated = '' AND a.attidentity = ''
AND    coalesce(pg_get_expr(d.adbin, d.adrelid), '') NOT LIKE 'nextval(%';

-- name: CountCompanyRows :one
SELECT count(*) FROM lk_ph_name WHERE tenant_id = @tenant_id::uuid;

-- name: CopyTail :execrows
WITH kk AS (SELECT generate_series(sqlc.arg(from_k)::int, sqlc.arg(to_k)::int) AS k, sqlc.arg(seed)::text AS seed),
     gg AS (SELECT generate_series(0, sqlc.arg(each)::int - 1) AS g),
     s AS (SELECT lk_ph_all, row_number() OVER (ORDER BY ctid) - 1 AS tail_row FROM lk_ph_name WHERE tenant_id = sqlc.arg(like_company)::uuid)
INSERT INTO lk_ph_name (lk_ph_columns)
SELECT lk_ph_values
FROM kk, gg, s
WHERE s.tail_row = (kk.k::bigint * sqlc.arg(each)::int + gg.g) % sqlc.arg(held)::bigint;

-- name: ReplicaSession :exec
SET session_replication_role = replica;
