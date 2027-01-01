-- Test-only seeds and probes of the purchase tables, run as the schema owner (or as the application role under a tenant where the test says so).

-- name: SeedCreditApplications :exec
-- 30,000 applications over five companies, 200 suppliers and 3,000 sources (a source keeps g % 5, so it is one company's, with ten applications).
INSERT INTO purchase.credit_applications (id, tenant_id, party_id, source_kind, source_id, target_kind, target_id, amount_paise, applied_on,
        created_at, created_by_membership_id)
SELECT md5('ca' || g)::uuid, md5('cpk' || (g % 5))::uuid, md5('sup' || (1 + g % 200))::uuid, 'payment', md5('src' || (g % 3000))::uuid,
       'bill', md5('tgt' || g)::uuid, 100, current_date, now() - (g || ' minutes')::interval, gen_random_uuid()
FROM generate_series(1, 30000) g;

-- name: SeedCreditApplicationReversals :exec
-- A reversal of every tenth application SeedCreditApplications wrote.
INSERT INTO purchase.credit_applications (id, tenant_id, party_id, source_kind, source_id, target_kind, target_id, amount_paise, reverses_id,
        reason, applied_on, created_at, created_by_membership_id)
SELECT md5('rev' || g)::uuid, md5('cpk' || (g % 5))::uuid, md5('sup' || (1 + g % 200))::uuid, 'payment', md5('src' || (g % 3000))::uuid,
       'bill', md5('tgt' || g)::uuid, 100, md5('ca' || g)::uuid, 'undone', current_date, now() - (g || ' seconds')::interval, gen_random_uuid()
FROM generate_series(10, 30000, 10) g;

-- name: CreditApplicationKeys :one
-- The company, an application of it that was reversed, and a source of the company the gate reads.
SELECT md5('cpk0')::uuid::text AS tenant_id, md5('ca10')::uuid::text AS application_id, md5('src10')::uuid::text AS source_id;

-- name: SeedJobWorkers :exec
-- Twenty job workers of the company md5('jwd0'), as the foreign key of the challans requires.
INSERT INTO purchase.suppliers (id, tenant_id, name, kind, state_code, is_active, version, created_at, updated_at, created_by_membership_id)
SELECT md5('jwdsup' || g)::uuid, md5('jwd0')::uuid, 'Job worker ' || g, 'other', '27', true, 0, now(), now(), gen_random_uuid() FROM generate_series(0, 19) g;

-- name: SeedChallansOfOneCompany :exec
-- 5,000 challans of the company md5('jwd0') over 700 days, one in ten open.
INSERT INTO purchase.jobwork_challans (seller, job_worker, id, tenant_id, number_seq, job_worker_id, challan_date, state,
        lines, total_value_paise, version, created_at, updated_at, created_by_membership_id)
SELECT '{}'::jsonb, '{}'::jsonb, gen_random_uuid(), md5('jwd0')::uuid, g, md5('jwdsup' || g % 20)::uuid, current_date - g % 700,
       CASE WHEN g % 10 = 0 THEN 'open' ELSE 'closed' END, '[]'::jsonb, 100, 0, now(), now(), gen_random_uuid()
FROM generate_series(1, 5000) g;

-- name: InsertJobWorkChallan :exec
-- One challan of the state and date the test names, backdated past what the domain would send.
INSERT INTO purchase.jobwork_challans (seller, job_worker, id, tenant_id, number_seq, job_worker_id, challan_date, state,
        lines, total_value_paise, version, created_at, updated_at, created_by_membership_id)
VALUES ('{}'::jsonb, '{}'::jsonb, sqlc.arg(id)::text::uuid, sqlc.arg(tenant_id)::text::uuid, sqlc.arg(number_seq)::bigint, sqlc.arg(job_worker_id)::text::uuid,
        sqlc.arg(challan_date)::date, sqlc.arg(state)::text, '[]'::jsonb, 100, 0, now(), now(), gen_random_uuid());

-- name: InsertAlertEmissionOfKind :exec
-- An alert emission of the kind the test names, to meet alert_emissions_kind_check.
INSERT INTO purchase.alert_emissions (tenant_id, kind, subject_id, emission_key, emitted_on)
VALUES (gen_random_uuid(), sqlc.arg(kind)::text, gen_random_uuid(), 'soon:2026-12-30', current_date);

-- name: InsertSupplierPaymentWithAuthors :exec
-- A payment with the authors the test names (a member, an operator person, both or neither), to meet chk_purchase_supplier_payments_one_author.
INSERT INTO purchase.supplier_payments
    (id, tenant_id, number_seq, supplier_id, amount_paise, method, reference, paid_on, on_account_paise, created_at, created_by_membership_id, operator_person_id)
VALUES (sqlc.arg(id)::text::uuid, sqlc.arg(tenant_id)::text::uuid, sqlc.arg(number_seq)::bigint, sqlc.arg(supplier_id)::text::uuid,
        1000, 'neft', '', current_date, 1000, now(), sqlc.narg(member_id)::text::uuid, sqlc.narg(operator_person_id)::text::uuid);

-- name: SeedOpeningPayables :exec
-- 5 companies of 3 imports each, 600 suppliers an import: per supplier an on-account payment (-1,000) and two bills (27,000 opening payables).
INSERT INTO purchase.opening_payables (id, tenant_id, supplier_id, kind, number, bill_date, due_on, terms_days, open_paise,
        paid_paise, outstanding_paise, import_id, version, created_at, created_by_membership_id, updated_at)
SELECT md5(sqlc.arg(seed)::text || 'op' || s.g)::uuid, md5(sqlc.arg(seed)::text || s.k)::uuid, md5(sqlc.arg(seed)::text || 'c' || s.k || '-' || s.j)::uuid,
       CASE WHEN s.m = 0 THEN 'on_account' ELSE 'bill' END, CASE WHEN s.m = 0 THEN 'OA-' ELSE 'B-' END || s.g,
       current_date - 200 + s.m, current_date - 200 + s.m + CASE WHEN s.m = 0 THEN 0 ELSE 30 END, CASE WHEN s.m = 0 THEN 0 ELSE 30 END,
       CASE WHEN s.m = 0 THEN -1000 ELSE 600 END, 0, CASE WHEN s.m = 0 THEN -1000 ELSE 600 END,
       md5(sqlc.arg(seed)::text || 'imp' || s.k || '-' || s.i)::uuid, 0, now(), gen_random_uuid(), now()
FROM (SELECT g, g % 3 AS m, (g / 3) % 600 AS j, (g / 1800) % 3 AS i, g / 5400 AS k FROM generate_series(0, 26999) g) s;

-- name: OpeningPayableImportKeys :one
-- One import and one supplier of the first company SeedOpeningPayables wrote.
SELECT md5(sqlc.arg(seed)::text || 'imp0-0')::uuid::text AS import_id, md5(sqlc.arg(seed)::text || 'c0-7')::uuid::text AS supplier_id;

-- name: CountOpeningPayablesOfImport :one
SELECT count(*) FROM purchase.opening_payables WHERE tenant_id = sqlc.arg(tenant_id)::text::uuid AND import_id = sqlc.arg(import_id)::text::uuid;

-- name: SeedSearchSuppliers :exec
-- Two suppliers of a company.
INSERT INTO purchase.suppliers (id, tenant_id, name, kind, state_code, is_active, version, created_at, updated_at, created_by_membership_id)
SELECT s, sqlc.arg(tenant_id)::text::uuid, 'Supplier ' || left(s::text, 4), 'other', '29', true, 0, now(), now(), gen_random_uuid()
FROM unnest(ARRAY[sqlc.arg(supplier_id)::text::uuid, sqlc.arg(other_id)::text::uuid]) s;

-- name: SeedSearchPayments :exec
-- Payments numbered 1000 to 2999; 1000, 1001 and 1002 are the supplier's (1000 and 1001 cash, 1002 neft and cancelled, 1000 paid 2026-11-02,
-- the others 2026-12-01); 1700 is another supplier's cancelled one.
INSERT INTO purchase.supplier_payments (id, tenant_id, number_seq, supplier_id, amount_paise, method, reference, paid_on,
        on_account_paise, created_at, created_by_membership_id, cancelled_at, cancel_reason, cancelled_by_membership_id)
SELECT gen_random_uuid(), sqlc.arg(tenant_id)::text::uuid, g, CASE WHEN g IN (1000, 1001, 1002) THEN sqlc.arg(supplier_id)::text::uuid ELSE sqlc.arg(other_id)::text::uuid END, 500,
       CASE WHEN g IN (1000, 1001) THEN 'cash' ELSE 'neft' END, '',
       CASE WHEN g = 1000 THEN date '2026-11-02' ELSE date '2026-12-01' END, 500,
       now() - (g || ' minutes')::interval, gen_random_uuid(),
       CASE WHEN g IN (1002, 1700) THEN now() END, CASE WHEN g IN (1002, 1700) THEN 'entered twice' ELSE '' END,
       CASE WHEN g IN (1002, 1700) THEN gen_random_uuid() END
FROM generate_series(1000, 2999) g;

-- name: SetGstinOfSupplier :exec
-- Writes a GSTIN beside an empty state, to meet chk_suppliers_state_with_gstin.
UPDATE purchase.suppliers SET gstin = sqlc.arg(gstin)::text WHERE id = sqlc.arg(id)::text::uuid;
