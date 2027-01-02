//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared test server,
// whose startup is bounded in TestMain.

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// purchaseReportSeed is 5 companies of 30,000 bills and as many debit notes, one a minute back from now,
// beside 5,000 companies of one (the long tail a SaaS table holds); analysed. It answers company 0.
func purchaseReportSeed(t *testing.T) uuid.UUID {
	t.Helper()
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	for _, stmt := range []string{
		`SET session_replication_role = replica`,
		`INSERT INTO purchase.suppliers (id, tenant_id, name, kind, state_code, created_at, updated_at, created_by_membership_id)
		 SELECT md5('prs' || g)::uuid, md5('pr' || (g % 5))::uuid, 'Supplier ' || g, 'other', '27', now(), now(), gen_random_uuid()
		 FROM generate_series(0, 999) g`,
		`INSERT INTO purchase.bills (supplier, id, tenant_id, number_seq, supplier_id, invoice_no, invoice_key, fiscal_year, bill_date, due_on, review,
			supplier_state, company_state, lines, taxable_paise, cgst_paise, sgst_paise, igst_paise, total_paise, outstanding_paise,
			created_at, updated_at, created_by_membership_id)
		 SELECT '{}'::jsonb, md5('prb' || g)::uuid, md5('pr' || (g % 5))::uuid, g, md5('prs' || (g % 1000))::uuid, 'I' || g, 'I' || g, '2026-27',
		        (now() - (g || ' minutes')::interval)::date, current_date + 30, 'ok', '27', '29',
		        '[{"gst_rate_bps": 500, "taxable_paise": 100, "cgst_paise": 0, "sgst_paise": 0, "igst_paise": 5}]'::jsonb,
		        100, 0, 0, 5, 105, 105, now(), now(), gen_random_uuid()
		 FROM generate_series(1, 150000) g`,
		`INSERT INTO purchase.debit_notes (note_date, seller, supplier, id, tenant_id, number_seq, supplier_id, bill_id, reason, lines, taxable_paise, igst_paise,
			amount_paise, created_at, created_by_membership_id, status, requested_at, supplier_credit_date, supplier_credit_paise, supplier_credit_tax)
		 SELECT current_date - (g / 1440)::int, '{}'::jsonb, '{}'::jsonb, gen_random_uuid(), md5('pr' || (g % 5))::uuid, g, md5('prs' || (g % 1000))::uuid, md5('prb' || g)::uuid, 'damaged',
		        '[{"gst_rate_bps": 500, "taxable_paise": 100, "cgst_paise": 0, "sgst_paise": 0, "igst_paise": 5}]'::jsonb,
		        100, 5, 105, now() - (g || ' minutes')::interval, gen_random_uuid(), 'issued', now(), current_date - (g / 1440)::int, 105,
		        '[{"gst_rate_bps": 500, "taxable_paise": 100, "cgst_paise": 0, "sgst_paise": 0, "igst_paise": 5}]'::jsonb
		 FROM generate_series(1, 150000) g`,
	} {
		_, err = owner.Exec(ctx, stmt)
		require.NoError(t, err)
	}
	for _, table := range []string{"purchase.suppliers", "purchase.bills", "purchase.debit_notes"} {
		tail := pgtest.Tail{Seed: "pr", From: 5, To: 5004, Each: 1, Like: pgtest.Company("pr", 0)}
		pgtest.SeedTail(t, owner, tail, table) // and analysed
	}
	var tid uuid.UUID
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('pr0')::uuid`).Scan(&tid))
	return tid
}

// The register's two sources walk (tenant_id, bill_date, id) and (tenant_id, supplier_credit_date, id) inside the
// period, under a custom and a generic plan.
func TestPurchaseRegister_UsesTheDateIndexesUnderCustomAndGenericPlans(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	tid := purchaseReportSeed(t)
	now := time.Now().UTC()
	for _, c := range []struct {
		name, index string
		values      map[string]any
	}{
		{"ListPurchaseRegisterBills", "idx_purchase_bills_tenant_bill_date",
			map[string]any{"date_to": now, "after_date": now.Add(-48 * time.Hour)}},
		{"ListPurchaseRegisterNotes", "idx_purchase_dn_tenant_credit_date",
			map[string]any{"date_to": now, "after_date": now.Add(-48 * time.Hour)}},
		{"ListPurchaseRegisterNoteCancellations", "idx_purchase_dn_tenant_cancelled_at",
			map[string]any{"period_end": now, "after_at": now.Add(-48 * time.Hour)}},
		{"ListPurchaseRegisterCancellations", "idx_purchase_bills_tenant_cancelled_at",
			map[string]any{"period_end": now, "after_at": now.Add(-48 * time.Hour)}},
	} {
		st := pgtest.ShippedStatement(t, "sql/purchase_reports.sql", c.name)
		for k, v := range map[string]any{"tenant_id": tid.String(), "after_id": uuid.Nil.String(), "after_rate": int32(-1),
			"rate_bps": nil, "supplier_id": nil, "itc_eligible": nil, "row_limit": int32(501)} {
			c.values[k] = v
		}
		args := st.Args(t, nil, c.values)
		for mode, plan := range map[string]func(pgx.Tx) (string, error){
			"custom":  func(dbtx pgx.Tx) (string, error) { return st.Plan(ctx, dbtx, args...) },
			"generic": func(dbtx pgx.Tx) (string, error) { return st.GenericPlan(ctx, dbtx, args...) },
		} {
			dbtx, err := purchasePool(t).Begin(ctx)
			require.NoError(t, err)
			rlstest.SetSessionTenant(t, ctx, dbtx, tenancy.ID(tid.String()))
			got, err := plan(dbtx)
			require.NoError(t, dbtx.Rollback(ctx))
			require.NoError(t, err)
			require.Contains(t, pgtest.IndexNames(got), c.index, "%s %s plan:\n%s", c.name, mode, got)
			require.NotContains(t, got, `"Node Type": "Seq Scan"`, "%s %s plan scans a table:\n%s", c.name, mode, got)
		}
	}
}

// The purchase lines walk the bills' date index, and so does their count.
func TestPurchaseLines_UsesTheDateIndexUnderCustomAndGenericPlans(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	tid := purchaseReportSeed(t)
	now := time.Now().UTC()
	for _, c := range []struct {
		name   string
		values map[string]any
	}{
		{"ListPurchaseLines", map[string]any{"after_date": now.Add(-48 * time.Hour), "after_id": uuid.Nil.String(),
			"after_line": int32(-1), "row_limit": int32(501)}},
		{"CountPurchaseLinesCapped", map[string]any{"date_from": now.Add(-48 * time.Hour), "row_cap": int32(5001)}},
	} {
		st := pgtest.ShippedStatement(t, "sql/purchase_reports.sql", c.name)
		c.values["tenant_id"], c.values["date_to"], c.values["supplier_id"], c.values["item_kind"] = tid.String(), now, nil, ""
		args := st.Args(t, nil, c.values)
		for mode, plan := range map[string]func(pgx.Tx) (string, error){
			"custom":  func(dbtx pgx.Tx) (string, error) { return st.Plan(ctx, dbtx, args...) },
			"generic": func(dbtx pgx.Tx) (string, error) { return st.GenericPlan(ctx, dbtx, args...) },
		} {
			dbtx, err := purchasePool(t).Begin(ctx)
			require.NoError(t, err)
			rlstest.SetSessionTenant(t, ctx, dbtx, tenancy.ID(tid.String()))
			got, err := plan(dbtx)
			require.NoError(t, dbtx.Rollback(ctx))
			require.NoError(t, err)
			require.Contains(t, pgtest.IndexNames(got), "idx_purchase_bills_tenant_bill_date", "%s %s plan:\n%s", c.name, mode, got)
			require.NotContains(t, got, `"Node Type": "Seq Scan"`, "%s %s plan scans a table:\n%s", c.name, mode, got)
		}
	}
}
