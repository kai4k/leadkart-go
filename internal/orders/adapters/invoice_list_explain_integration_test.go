//go:build integration

// arch-test:no-timeout-needed — per-test clone database; bulk statements as the schema owner, on t.Context().
// arch-test:sql-contract — the invoices list's plans on real Postgres under RLS.

package adapters_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

// Every shape of the invoices list reads an index, whole-company shapes walking theirs in the sort's order with
// the keyset in its Index Cond: the issue index, and for open and overdue the open receivables' one. Cancelled
// reads the cancellation notes and sorts them.
func TestInvoiceList_EveryShapeUsesItsIndex(t *testing.T) {
	t.Parallel()
	owner, err := pgx.Connect(t.Context(), sharedPG.OwnerDSN(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(t.Context())) })
	mine := "tenant_id IN (SELECT md5('il' || g)::uuid FROM generate_series(0, 2) g)"
	_, err = owner.Exec(t.Context(), `SET session_replication_role = replica`)
	require.NoError(t, err)
	// 3 companies of 40,000 invoices over 2,000 customers; one in two still owed
	_, err = owner.Exec(t.Context(), `INSERT INTO orders.invoices (id, tenant_id, order_id, number_kind, number_financial_year, number_seq,
			number_display, subtotal_paise, tax_paise, grand_total_paise, issued_at, issued_by_membership_id, terms_days, due_on,
			company_state_code, place_of_supply, round_off_rule, customer_lead_id, buyer_name, seller_gstin, buyer, seller, payment_details, terms)
		SELECT md5('ilinv' || g)::uuid, md5('il' || (g % 3))::uuid, gen_random_uuid(), 'invoice', '2026-27', g, 'INV/' || g, 1000, 0, 1000,
		       now() - (g || ' minutes')::interval, gen_random_uuid(), 30, current_date + ((g % 400) - 300), '29', '29', false,
		       md5('ic' || (g % 2000))::uuid, 'Buyer', '29ABCDE1234F1Z5', '{}', '{}', '{}', '{}'
		FROM generate_series(1, 120000) g`)
	require.NoError(t, err)
	_, err = owner.Exec(t.Context(), `INSERT INTO orders.receivables (tenant_id, invoice_id, order_id, customer_lead_id, invoice_number, issued_at,
			billed_paise, received_paise, credited_paise, outstanding_paise, updated_at, created_by_membership_id, due_on)
		SELECT tenant_id, id, order_id, customer_lead_id, number_display, issued_at, 1000, CASE WHEN (number_seq / 10) % 2 = 0 THEN 0 ELSE 1000 END, 0,
		       CASE WHEN (number_seq / 10) % 2 = 0 THEN 1000 ELSE 0 END, now(), gen_random_uuid(), due_on
		FROM orders.invoices WHERE `+mine)
	require.NoError(t, err)
	// one invoice in 200 was cancelled, one in 4 had goods returned (a plain credit note)
	_, err = owner.Exec(t.Context(), `INSERT INTO orders.credit_notes (id, tenant_id, invoice_id, number_kind, number_financial_year, number_seq,
			number_display, reason, amount_paise, issued_at, issued_by_membership_id, taxable_value_paise, cgst_paise, sgst_paise,
			igst_paise, round_off_paise, lines)
		SELECT gen_random_uuid(), tenant_id, id, CASE WHEN number_seq % 200 < 3 THEN 'cancellation_note' ELSE 'credit_note' END, '2026-27',
		       number_seq, 'CN/' || number_seq, 'reason', 1000, now(),
		       gen_random_uuid(), 1000, 0, 0, 0, 0, '[{}]'
		FROM orders.invoices WHERE (number_seq % 200 < 3 OR number_seq % 4 = 0) AND `+mine)
	require.NoError(t, err)
	pgtest.Analyze(t, owner, "orders.invoices", "orders.receivables", "orders.credit_notes")

	var tid string
	var today time.Time
	require.NoError(t, owner.QueryRow(t.Context(), `SELECT md5('il1')::uuid::text, current_date`).Scan(&tid, &today))
	rows, err := owner.Query(t.Context(), `SELECT md5('ic' || g)::uuid::text FROM unnest(ARRAY[1, 21, 41, 61, 81]) g`)
	require.NoError(t, err)
	customers, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)

	const (
		issued     = "idx_orders_invoices_tenant_issued"
		openIssued = "idx_orders_receivables_tenant_issued"
		byCustomer = "idx_orders_invoices_customer_issued"
		bySerial   = "idx_orders_invoices_number_seq"
		cancelled  = "uq_orders_credit_notes_cancellation"
	)
	from, to := today.AddDate(0, 0, -30), today
	for _, c := range []struct {
		name  string
		q     query.InvoiceReadQuery
		index string
		sorts bool
	}{
		{"all", query.InvoiceReadQuery{}, issued, false},
		{"issued range", query.InvoiceReadQuery{IssuedFrom: &from, IssuedTo: &to}, issued, false},
		{"paid", query.InvoiceReadQuery{Status: query.InvoicePaid}, issued, false},
		// the company's few cancellation notes, sorted: never a walk over its whole history
		{"cancelled", query.InvoiceReadQuery{Status: query.InvoiceCancelled}, cancelled, true},
		{"open", query.InvoiceReadQuery{Status: query.InvoiceOpen}, openIssued, false},
		{"overdue", query.InvoiceReadQuery{Status: query.InvoiceOverdue}, openIssued, false},
		{"customer", query.InvoiceReadQuery{CustomerLeadID: customers[0]}, byCustomer, true},
		{"scope", query.InvoiceReadQuery{RestrictToLeads: true, LeadIDs: customers}, byCustomer, true},
		{"number", query.InvoiceReadQuery{Number: "INV/41", NumberSeq: 41}, bySerial, true},
	} {
		for _, dir := range []struct {
			dir listquery.Dir
			cmp string
		}{{listquery.Desc, "<"}, {listquery.Asc, ">"}} {
			t.Run(c.name+"/"+string(dir.dir), func(t *testing.T) { // arch-test:serial — shares one seeded table
				q := c.q
				q.Today, q.Sort = today, listquery.Sort{Key: query.InvoiceSortIssued, Dir: dir.dir}
				cursor := pagination.Cursor{ID: uuid.NewString(), SortValue: today.AddDate(0, 0, -20)}
				params, err := adapters.InvoicesPageParams(tenancy.ID(tid), q, cursor, 51)
				require.NoError(t, err)
				statement, id := "ListInvoices", "id"
				if c.index == cancelled {
					statement = "ListCancelledInvoices"
				}
				if c.index == openIssued {
					statement, id = "ListOpenInvoices", "document_id"
				}
				statement += map[listquery.Dir]string{listquery.Desc: "Desc", listquery.Asc: "Asc"}[dir.dir]
				plan := listPlan(t, tenancy.ID(tid), "sql/invoice_list.sql", statement, params)
				keyset := ""
				if !c.sorts {
					keyset = "ROW(issued_at, " + id + ") " + dir.cmp + " ROW("
				}
				requireInvoiceWalk(t, plan, c.index, keyset, c.sorts)
				count, err := adapters.InvoicesCountParams(tenancy.ID(tid), q, 100_001)
				require.NoError(t, err)
				counted := listPlan(t, tenancy.ID(tid), "sql/orders_export_counts.sql",
					strings.Replace(strings.TrimSuffix(strings.TrimSuffix(statement, "Desc"), "Asc"), "List", "Count", 1)+"Capped", count)
				require.NotContains(t, counted, `"Node Type": "Seq Scan"`, counted)
				if c.index == cancelled {
					require.NotContains(t, pgtest.IndexNames(plan), issued, plan)
				}
			})
		}
	}
}

// requireInvoiceWalk requires index among the plan's reads, the keyset (if any) in its Index Cond, neither invoices
// nor receivables read whole, and no sort unless sorts allows one.
func requireInvoiceWalk(t *testing.T, plan, index, keyset string, sorts bool) {
	t.Helper()
	read, bounded := false, keyset == ""
	pgtest.ParsePlan(t, plan).Walk(func(n pgtest.PlanNode) {
		switch {
		case n.NodeType == "Seq Scan" && (n.Relation == "invoices" || n.Relation == "receivables"):
			t.Errorf("the plan scans %s:\n%s", n.Relation, plan)
		case strings.Contains(n.NodeType, "Sort") && !sorts:
			t.Errorf("the plan sorts (%s):\n%s", n.NodeType, plan)
		}
		if n.IndexName == index {
			read, bounded = true, bounded || strings.Contains(n.IndexCond, keyset)
		}
	})
	if !read || !bounded {
		t.Errorf("the plan does not walk %s bounded by %q:\n%s", index, keyset, plan)
	}
}

// An open or overdue list holds only invoices whose receivable is open, with a typed number or without: one issued
// a moment ago is on the whole list, not yet on those.
func TestInvoiceList_OpenAndOverdueWithANumberNeedAReceivable(t *testing.T) {
	t.Parallel()
	owner, err := pgx.Connect(t.Context(), sharedPG.OwnerDSN(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(t.Context())) })
	tid := uuid.NewString()
	_, err = owner.Exec(t.Context(), `SET session_replication_role = replica`)
	require.NoError(t, err)
	_, err = owner.Exec(t.Context(), `INSERT INTO orders.invoices (id, tenant_id, order_id, number_kind, number_financial_year, number_seq,
			number_display, subtotal_paise, tax_paise, grand_total_paise, issued_at, issued_by_membership_id, terms_days, due_on,
			company_state_code, place_of_supply, round_off_rule, customer_lead_id, buyer_name, seller_gstin, buyer, seller, payment_details, terms)
		VALUES (gen_random_uuid(), $1, gen_random_uuid(), 'invoice', '2026-27', 7, 'INV/7', 1000, 0, 1000, now(), gen_random_uuid(), 30,
		        current_date + 30, '29', '29', false, gen_random_uuid(), 'Buyer', '29ABCDE1234F1Z5', '{}', '{}', '{}', '{}')`, tid)
	require.NoError(t, err)

	reader := adapters.NewInvoiceListReader(sharedPG.Pool(t), pg.NewTransactor(sharedPG.Pool(t)))
	// today is a month past the due date for overdue, so only the missing receivable keeps the row out of either
	today := time.Now()
	for status, c := range map[query.InvoiceStatus]struct {
		today time.Time
		rows  int
	}{"": {today, 1}, query.InvoiceOpen: {today, 0}, query.InvoiceOverdue: {today.AddDate(0, 2, 0), 0}} {
		q := query.InvoiceReadQuery{Number: "INV/7", NumberSeq: 7, Status: status, Today: c.today,
			Sort: listquery.Sort{Key: query.InvoiceSortIssued, Dir: listquery.Desc}}
		rows, err := reader.ListInvoices(t.Context(), tenancy.ID(tid), q, pagination.Cursor{}, 51)
		require.NoError(t, err)
		require.Len(t, rows, c.rows, "status %q", status)
	}
}
