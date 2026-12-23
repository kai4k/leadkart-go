-- Test-only seeds and probes of the dispatch tables, run as the schema owner or under a tenant's RLS (ADR 0004: tests write no SQL of their own).

-- name: SetSessionReplicaRole :exec
-- Lets a bulk seed skip the foreign keys and triggers for the rest of the session (the owner connection only).
SELECT set_config('session_replication_role', 'replica', false);

-- name: Md5Uuid :one
-- The uuid a seed derived from a word: seeds name their keys md5('<word>'), so a test can name them again.
SELECT md5(sqlc.arg(word)::text)::uuid::text;

-- name: SeedNotesOfOneCompany :exec
-- 40,000 notes of one company (md5('nt0')) over 5,000 leads, two years of orders, a status mix.
INSERT INTO dispatch.consignment_notes (id, tenant_id, order_id, customer_lead_id, status, carrier_name, box_count, weight_grams, created_at, created_by_membership_id, packed_at, docket_number, dispatched_at, expected_delivery_at)
SELECT gen_random_uuid(), md5('nt0')::uuid, gen_random_uuid(), md5('nl' || (g % 5000))::uuid,
       (ARRAY['pending','dispatched','in_transit','delivered','failed'])[1 + g % 5], 'BlueDart', 1, 1000,
       now() - (g || ' minutes')::interval, gen_random_uuid(), now() - (g || ' minutes')::interval, 'D' || g,
       CASE WHEN g % 5 IN (0, 4) THEN NULL ELSE now() - (g || ' minutes')::interval END,
       CASE WHEN g % 7 = 0 THEN NULL ELSE now() + ((g % 40000) || ' minutes')::interval END
FROM generate_series(1, 40000) g;

-- name: SeedNotesOfFiveCompanies :exec
-- 20,000 notes over five companies (md5('nt1') .. md5('nt5')).
INSERT INTO dispatch.consignment_notes (id, tenant_id, order_id, customer_lead_id, status, carrier_name, box_count, weight_grams, created_at, created_by_membership_id, packed_at, docket_number, dispatched_at, expected_delivery_at)
SELECT gen_random_uuid(), md5('nt' || (1 + g % 5))::uuid, gen_random_uuid(), md5('no' || (g % 2500))::uuid,
       (ARRAY['pending','dispatched','in_transit','delivered','failed'])[1 + g % 5], 'BlueDart', 1, 1000,
       now() - (g || ' minutes')::interval, gen_random_uuid(), now() - (g || ' minutes')::interval, 'D' || g,
       CASE WHEN g % 5 IN (0, 4) THEN NULL ELSE now() - (g || ' minutes')::interval END,
       CASE WHEN g % 7 = 0 THEN NULL ELSE now() + ((g % 40000) || ' minutes')::interval END
FROM generate_series(1, 20000) g;

-- name: PadConsignmentDocket :exec
UPDATE dispatch.consignment_notes SET docket_number = '  Pad-7 ' WHERE id = sqlc.arg(id)::text::uuid;

-- name: SeedConsignmentNote :exec
-- One note of a customer lead with the status and dates the test names, the dispatch attempt fields a dispatching or failed note holds.
INSERT INTO dispatch.consignment_notes (id, tenant_id, order_id, customer_lead_id, status, carrier_name, docket_number, box_count, weight_grams,
                                        expected_delivery_at, dispatched_at, created_at, created_by_membership_id, packed_at,
                                        dispatch_attempt_id, dispatch_requested_at, dispatch_requested_by, dispatch_failure_code, dispatch_failed_at)
VALUES (sqlc.arg(id)::text::uuid, sqlc.arg(tenant_id)::text::uuid, sqlc.arg(order_id)::text::uuid, sqlc.arg(lead_id)::text::uuid, sqlc.arg(status)::text,
        'Speedline Cargo', 'D-1', 3, 1000, sqlc.narg(expected_at)::timestamptz, sqlc.narg(dispatched_at)::timestamptz,
        sqlc.arg(created_at)::timestamptz, sqlc.arg(created_by)::text::uuid, sqlc.arg(created_at)::timestamptz,
        CASE WHEN sqlc.arg(status)::text IN ('dispatching', 'dispatch_failed') THEN gen_random_uuid() END,
        CASE WHEN sqlc.arg(status)::text IN ('dispatching', 'dispatch_failed') THEN sqlc.arg(created_at)::timestamptz END,
        CASE WHEN sqlc.arg(status)::text IN ('dispatching', 'dispatch_failed') THEN gen_random_uuid() END,
        CASE WHEN sqlc.arg(status)::text = 'dispatch_failed' THEN 'order_not_invoiced' ELSE '' END,
        CASE WHEN sqlc.arg(status)::text = 'dispatch_failed' THEN sqlc.arg(created_at)::timestamptz END);

-- name: SeedRealisticNotes :exec
-- A company's notes the way a real one looks (about 1% open, the rest delivered or failed) beside twenty others of 300 notes and 60 leads.
INSERT INTO dispatch.consignment_notes (id, tenant_id, order_id, customer_lead_id, status, carrier_name, docket_number, box_count, weight_grams,
                                        expected_delivery_at, dispatched_at, created_at, created_by_membership_id, packed_at)
SELECT gen_random_uuid(), c.id, gen_random_uuid(), md5('dl' || c.id || (g % c.leads))::uuid,
       CASE WHEN g % 100 = 0 THEN 'pending' WHEN g % 100 = 1 THEN 'in_transit' WHEN g % 100 = 2 THEN 'dispatched'
            WHEN g % 100 = 3 THEN 'failed' ELSE 'delivered' END,
       'Speedline Cargo', 'CN-' || g, 3, 1000,
       timestamptz '2026-01-01' + g * interval '80 minutes' + interval '5 days',
       timestamptz '2026-01-01' + g * interval '80 minutes' + interval '1 day',
       timestamptz '2026-01-01' + g * interval '80 minutes', md5('dm')::uuid, timestamptz '2026-01-01' + g * interval '80 minutes'
FROM (SELECT sqlc.arg(tenant_id)::text::uuid AS id, sqlc.arg(n)::int AS n, sqlc.arg(leads)::int AS leads
      UNION ALL SELECT md5('do' || k)::uuid, 300, 60 FROM generate_series(1, 20) k) c
CROSS JOIN LATERAL generate_series(1, c.n) g;

-- name: RealisticNotesLead :one
-- The k-th customer lead of the company SeedRealisticNotes seeded.
SELECT md5('dl' || sqlc.arg(tenant_id)::text::uuid || sqlc.arg(k)::text)::uuid::text;
