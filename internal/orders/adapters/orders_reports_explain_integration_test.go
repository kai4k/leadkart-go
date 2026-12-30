//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer,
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

// reportSeed is 5 companies of 30,000 invoices and as many credit notes, one a minute back from now, beside
// 5,000 companies of one (the long tail a SaaS table holds); analysed. It answers company 0.
func reportSeed(t *testing.T) uuid.UUID {
	t.Helper()
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	for _, stmt := range []string{
		`SET session_replication_role = replica`,
		`INSERT INTO orders.orders (id, tenant_id, approved_quotation_id, customer_lead_id, state, created_at, created_by_membership_id,
			number_seq, seller_membership_id, company_state_code, place_of_supply, round_off_rule)
		 SELECT md5('rpo' || g)::uuid, md5('rp' || (g % 5))::uuid, gen_random_uuid(), md5('rpl' || (g % 400))::uuid, 'invoiced',
		        now() - (g || ' minutes')::interval, gen_random_uuid(), g, gen_random_uuid(), '29', '29', false
		 FROM generate_series(1, 150000) g`,
		`INSERT INTO orders.invoices (id, tenant_id, order_id, number_kind, number_financial_year, number_seq, number_display, subtotal_paise,
			tax_paise, grand_total_paise, issued_at, issued_by_membership_id, terms_days, due_on, company_state_code, place_of_supply,
			round_off_rule, customer_lead_id, buyer_name, seller_gstin, buyer, seller, payment_details, terms, tax_lines)
		 SELECT md5('rpi' || g)::uuid, md5('rp' || (g % 5))::uuid, md5('rpo' || g)::uuid, 'invoice', '2026-27', g, 'INV/' || g, 1000, 0, 1000,
		        now() - (g || ' minutes')::interval, gen_random_uuid(), 30, current_date + 30, '29', '29', false,
		        md5('rpl' || (g % 400))::uuid, 'Buyer', '29ABCDE1234F1Z5', '{}', '{}', '{}', '{}',
		        '[{"hsn_code": "3004", "uqc": "PAC", "quantity": 1, "gst_rate_bps": 1200, "taxable_value_paise": 100, "cgst_paise": 6, "sgst_paise": 6, "igst_paise": 0}]'::jsonb
		 FROM generate_series(1, 150000) g`,
		`INSERT INTO orders.credit_notes (id, tenant_id, invoice_id, number_kind, number_financial_year, number_seq, number_display, reason,
			amount_paise, issued_at, issued_by_membership_id, taxable_value_paise, cgst_paise, sgst_paise, igst_paise, round_off_paise, lines)
		 SELECT gen_random_uuid(), md5('rp' || (g % 5))::uuid, md5('rpi' || g)::uuid, 'credit_note', '2026-27', g, 'CN/' || g, 'return', 100,
		        now() - (g || ' minutes')::interval, gen_random_uuid(), 100, 0, 0, 0, 0, '[{"line": 0, "hsn_code": "3004", "uqc": "PAC", "quantity": 1, "gst_rate_bps": 1200, "taxable_value_paise": 100, "cgst_paise": 6, "sgst_paise": 6, "igst_paise": 0}]'::jsonb
		 FROM generate_series(1, 150000) g`,
	} {
		_, err = owner.Exec(ctx, stmt)
		require.NoError(t, err)
	}
	for _, table := range []string{"orders.orders", "orders.invoices", "orders.credit_notes"} {
		tail := pgtest.Tail{Seed: "rp", From: 5, To: 5004, Each: 1, Like: pgtest.Company("rp", 0)}
		pgtest.SeedTail(t, owner, tail, table) // and analysed
	}
	var tid uuid.UUID
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('rp0')::uuid`).Scan(&tid))
	return tid
}

// The registers' two sources walk (tenant_id, issued_at, id) inside the period, under a custom and a generic plan.
func TestSalesRegister_UsesTheIssuedIndexesUnderCustomAndGenericPlans(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	tid := reportSeed(t)
	now := time.Now().UTC()
	for _, c := range []struct {
		name  string
		index string
	}{
		{"ListSalesRegisterInvoices", "idx_orders_invoices_tenant_issued"},
		{"ListSalesRegisterNotes", "idx_orders_credit_notes_tenant_issued"},
	} {
		st := pgtest.ShippedStatement(t, "sql/orders_reports.sql", c.name)
		args := st.Args(t, nil, map[string]any{
			"tenant_id": tid.String(), "period_start": now.Add(-48 * time.Hour), "period_end": now,
			"after_at": now.Add(-47 * time.Hour), "after_id": uuid.Nil.String(), "restrict_leads": false, "lead_ids": []string{},
			"row_limit": int32(501),
		})
		for mode, plan := range map[string]func(pgx.Tx) (string, error){
			"custom":  func(dbtx pgx.Tx) (string, error) { return st.Plan(ctx, dbtx, args...) },
			"generic": func(dbtx pgx.Tx) (string, error) { return st.GenericPlan(ctx, dbtx, args...) },
		} {
			dbtx, err := ordersPool(t).Begin(ctx)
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

// GSTR-1's reads walk the same (tenant_id, issued_at, id) indexes.
func TestGSTSource_UsesTheIssuedIndexesUnderCustomAndGenericPlans(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	tid := reportSeed(t)
	now := time.Now().UTC()
	for _, c := range []struct {
		name    string
		indexes []string
	}{
		{"ListGSTInvoiceLines", []string{"idx_orders_invoices_tenant_issued"}},
		{"ListGSTNoteLines", []string{"idx_orders_credit_notes_tenant_issued"}},
		{"ListDocSeries", []string{"idx_orders_invoices_tenant_issued", "idx_orders_credit_notes_tenant_issued"}},
		{"ListGSTSellerGSTINs", []string{"idx_orders_invoices_tenant_issued"}},
	} {
		st := pgtest.ShippedStatement(t, "sql/orders_reports.sql", c.name)
		values := map[string]any{"tenant_id": tid.String(), "period_start": now.Add(-48 * time.Hour), "period_end": now}
		if c.name == "ListGSTInvoiceLines" || c.name == "ListGSTNoteLines" {
			values["row_limit"] = int32(501)
		}
		args := st.Args(t, nil, values)
		for mode, plan := range map[string]func(pgx.Tx) (string, error){
			"custom":  func(dbtx pgx.Tx) (string, error) { return st.Plan(ctx, dbtx, args...) },
			"generic": func(dbtx pgx.Tx) (string, error) { return st.GenericPlan(ctx, dbtx, args...) },
		} {
			dbtx, err := ordersPool(t).Begin(ctx)
			require.NoError(t, err)
			rlstest.SetSessionTenant(t, ctx, dbtx, tenancy.ID(tid.String()))
			got, err := plan(dbtx)
			require.NoError(t, dbtx.Rollback(ctx))
			require.NoError(t, err)
			for _, index := range c.indexes {
				require.Contains(t, pgtest.IndexNames(got), index, "%s %s plan:\n%s", c.name, mode, got)
			}
			require.NotContains(t, got, `"Node Type": "Seq Scan"`, "%s %s plan scans a table:\n%s", c.name, mode, got)
		}
	}
}
