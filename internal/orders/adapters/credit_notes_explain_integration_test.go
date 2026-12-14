//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer,
// whose startup is bounded in TestMain.
// arch-test:raw-sql-justified — seeds 30,000 credit notes in one statement as the schema owner (FK triggers
// off: the plan, not the invoice graph, is under test) and plans the SHIPPED statement text.

package adapters_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

// RG2-M11: the credit notes of one invoice (LB-9, and the mint's cap check) name their company and are
// read through (tenant, invoice, issued_at) under a custom and a generic plan, already in issue order,
// with realistic statistics (5 companies, 6,000 notes each over 2,000 invoices).
func TestCreditNotesOfAnInvoice_UseTheirIndexUnderCustomAndGenericPlans(t *testing.T) {
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	// beside the long tail of small companies a SaaS table holds (lane CR): 5,000 companies of one credit note
	tail := pgtest.Tail{Seed: "cn", From: 5, To: 5004, Each: 1, Like: pgtest.Company("cn", 0)}
	sharedPG.GiveBack(t, pgtest.Rows{Table: "orders.credit_notes", Where: "tenant_id IN (SELECT md5('cn' || g)::uuid FROM generate_series(0, 4) g)"},
		tail.Rows("orders.credit_notes"))
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO orders.credit_notes (id, tenant_id, invoice_id, number_kind, number_financial_year, number_seq, number_display,
			reason, amount_paise, issued_at, issued_by_membership_id,
			taxable_value_paise, cgst_paise, sgst_paise, igst_paise, round_off_paise, lines)
		SELECT gen_random_uuid(), md5('cn' || (g % 5))::uuid, md5('ci' || (g % 10000))::uuid, 'credit_note', '2026-27', g, 'CN/2026-27/' || g,
		       'return', 100, now() - (g || ' minutes')::interval, gen_random_uuid(),
		       100, 0, 0, 0, 0, '[{"line": 0, "taxable_value_paise": 100}]'::jsonb
		FROM generate_series(1, 30000) g`)
	require.NoError(t, err)
	pgtest.SeedTail(t, owner, tail, "orders.credit_notes") // and analysed
	var tid, inv uuid.UUID
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('cn0')::uuid, md5('ci5')::uuid`).Scan(&tid, &inv))

	st := pgtest.ShippedStatement(t, "sql/credit_notes.sql", "ListCreditNotesByInvoice")
	args := st.Args(t, nil, map[string]any{"tenant_id": tid.String(), "invoice_id": inv.String()})
	for mode, plan := range map[string]func(pgx.Tx) (string, error){
		"custom":  func(dbtx pgx.Tx) (string, error) { return st.Plan(ctx, dbtx, args...) },
		"generic": func(dbtx pgx.Tx) (string, error) { return st.GenericPlan(ctx, dbtx, args...) },
	} {
		dbtx, err := ordersPool(t).Begin(ctx)
		require.NoError(t, err)
		rlstest.SetSessionTenant(t, ctx, dbtx, tid.String())
		got, err := plan(dbtx)
		require.NoError(t, dbtx.Rollback(ctx))
		require.NoError(t, err)
		require.Equal(t, []string{"idx_orders_credit_notes_tenant_invoice"}, pgtest.IndexNames(got), "%s plan reads another index:\n%s", mode, got)
		require.NotContains(t, got, `"Node Type": "Seq Scan"`, "%s plan scans the table", mode)
	}
}
