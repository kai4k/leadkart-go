//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; bulk statements as the schema owner, on t.Context().
// arch-test:sql-contract — the Due list's sorts and filters on real Postgres under RLS.
// arch-test:raw-sql-justified — seeds receivables as the schema owner (FK triggers off: the list's order, not the
// invoice graph, is under test) and spreads the plan gate's amounts and issue dates.

package adapters_test

import (
	"context"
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
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
)

// Every offered sort of the Due list pages in one order over invoices and opening receivables alike (the stored
// outstanding, not the billed amount), and each filter returns exactly its rows.
func TestReceivableSorts_OrderAndPagesAgree(t *testing.T) {
	pool := ordersPool(t)
	store := adapters.NewReceivableStore(pool, pg.NewTransactor(pool))
	tid := tenant.ID(uuid.NewString())
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	owner, err := pgx.Connect(t.Context(), sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(t.Context())) })
	sharedPG.GiveBack(t, pgtest.Rows{Table: "orders.receivables", Where: "tenant_id = '" + tid.String() + "'"})
	_, err = owner.Exec(t.Context(), `SET session_replication_role = replica`)
	require.NoError(t, err)
	// number, opening?, billed, outstanding, in cheques, issued day, due day (days from 2027-01-01)
	for _, r := range []struct {
		number                         string
		opening                        bool
		billed, outstanding, inCheques int64
		issued, due                    int
	}{
		{"INV-1", false, 900, 300, 0, 3, 10},
		{"INV-2", false, 500, 500, 200, 1, 30},
		{"OLD-3", true, 400, 400, 0, 2, 20},
		{"INV-4", false, 100, 100, 0, 4, 40},
		{"OLD-5", true, 800, 200, 0, 5, 50},
	} {
		invoice, opening := "gen_random_uuid()", "NULL"
		order := "gen_random_uuid()"
		if r.opening {
			invoice, order, opening = "NULL", "NULL", "gen_random_uuid()"
		}
		_, err = owner.Exec(t.Context(), `INSERT INTO orders.receivables (tenant_id, invoice_id, order_id, opening_receivable_id, customer_lead_id,
				invoice_number, issued_at, billed_paise, received_paise, credited_paise, outstanding_paise, in_cheques_paise, updated_at,
				created_by_membership_id, due_on)
			VALUES ($1, `+invoice+`, `+order+`, `+opening+`, gen_random_uuid(), $2, timestamptz '2027-01-01 00:00:00Z' + make_interval(days => $3),
				$4::bigint, $4::bigint - $5::bigint, 0, $5::bigint, $6, now(), gen_random_uuid(), date '2027-01-01' + $7::int)`,
			tid.String(), r.number, r.issued, r.billed, r.outstanding, r.inCheques, r.due)
		require.NoError(t, err)
	}

	numbers := func(f query.ReceivableFilter, size int) []string {
		t.Helper()
		out, cursor := []string{}, pagination.Cursor{}
		for range 10 {
			page, err := store.ListOpen(ctx, tid, f, cursor, size)
			require.NoError(t, err)
			for _, v := range page {
				out = append(out, v.InvoiceNumber)
			}
			if len(page) < size {
				return out
			}
			last := page[len(page)-1]
			cursor = pagination.Cursor{ID: last.DocumentID, SortValue: last.DueOn}
			switch f.Sort.Key {
			case query.ReceivableSortOutstanding:
				cursor.Num = &last.OutstandingPaise
			case query.ReceivableSortIssued:
				cursor.SortValue = last.IssuedAt
			}
		}
		t.Fatal("the pages never end")
		return nil
	}
	for _, c := range []struct {
		sort listquery.Sort
		want []string
	}{
		{listquery.Sort{}, []string{"INV-1", "OLD-3", "INV-2", "INV-4", "OLD-5"}},
		{listquery.Sort{Key: "outstanding", Dir: listquery.Desc}, []string{"INV-2", "OLD-3", "INV-1", "OLD-5", "INV-4"}},
		{listquery.Sort{Key: "outstanding", Dir: listquery.Asc}, []string{"INV-4", "OLD-5", "INV-1", "OLD-3", "INV-2"}},
		{listquery.Sort{Key: "issued", Dir: listquery.Desc}, []string{"OLD-5", "INV-4", "INV-1", "OLD-3", "INV-2"}},
	} {
		require.Equal(t, c.want, numbers(query.ReceivableFilter{Sort: c.sort}, 2), c.sort)
	}

	day := func(n int) *time.Time {
		at := time.Date(2027, 1, 1+n, 0, 0, 0, 0, time.UTC)
		return &at
	}
	lo, hi := int64(200), int64(400)
	bySmallest := listquery.Sort{Key: "outstanding", Dir: listquery.Asc}
	require.Equal(t, []string{"INV-1", "OLD-3"}, numbers(query.ReceivableFilter{IssuedFrom: day(2), IssuedTo: day(4), Sort: bySmallest}, 10), "issued, to excluded")
	require.Equal(t, []string{"OLD-5", "INV-1", "OLD-3"}, numbers(query.ReceivableFilter{OutstandingMin: &lo, OutstandingMax: &hi, Sort: bySmallest}, 10))
	require.Equal(t, []string{"INV-2"}, numbers(query.ReceivableFilter{ChequeInHand: true}, 10))
	require.Equal(t, []string{"OLD-3", "OLD-5"}, numbers(query.ReceivableFilter{NumberPrefix: "old"}, 10))
}

// The Due list's outstanding and issue-date sorts each walk their own partial index over the company's open documents,
// whole and by due range, never sorting; one customer and a rep's scope read the customer index and sort what it
// returns. That the default sort still walks the open-due index is TestReceivablesList_UsesTheOpenDueIndex.
func TestReceivableSorts_ReadTheirIndex(t *testing.T) {
	owner, tid, today, customers := seedReceivableBook(t)
	// amounts and issue dates that differ, as a real book's do (the seed gives every open bill one amount and instant)
	_, err := owner.Exec(t.Context(), `UPDATE orders.receivables
		SET billed_paise = billed_paise + abs(hashtext(document_id::text)) % 100000,
		    outstanding_paise = outstanding_paise + abs(hashtext(document_id::text)) % 100000,
		    issued_at = due_on - interval '30 days'
		WHERE tenant_id IN (SELECT md5('rl' || g)::uuid FROM generate_series(0, 59) g) AND outstanding_paise >= 1`)
	require.NoError(t, err)
	pgtest.Analyze(t, owner, "orders.receivables")

	yesterday := today.AddDate(0, 0, -1)
	amount := int64(40000)
	var gate []pgtest.SortGateRow
	for _, sort := range []struct {
		sort                     listquery.Sort
		statement, index, keyset string
	}{
		{listquery.Sort{Key: "outstanding", Dir: listquery.Desc}, "ListReceivablesByOutstandingDesc", "idx_orders_receivables_tenant_outstanding", "ROW(outstanding_paise, document_id) < ROW("},
		{listquery.Sort{Key: "outstanding", Dir: listquery.Asc}, "ListReceivablesByOutstandingAsc", "idx_orders_receivables_tenant_outstanding", "ROW(outstanding_paise, document_id) > ROW("},
		{listquery.Sort{Key: "issued", Dir: listquery.Desc}, "ListReceivablesByIssuedDesc", "idx_orders_receivables_tenant_issued", "ROW(issued_at, document_id) < ROW("},
	} {
		cursor := pagination.Cursor{Num: &amount, SortValue: today.AddDate(0, 0, -100), ID: uuid.NewString()}
		for _, c := range []struct {
			name   string
			filter query.ReceivableFilter
			sorts  bool
		}{
			{"none", query.ReceivableFilter{}, false},
			{"overdue", query.ReceivableFilter{DueTo: &yesterday}, false},
			{"customer", query.ReceivableFilter{CustomerLeadID: customers[0]}, true},
			{"scope", query.ReceivableFilter{RestrictToLeads: true, LeadIDs: customers}, true},
		} {
			f := c.filter
			f.Sort = sort.sort
			params, err := adapters.ReceivablesPageParams(tenant.ID(tid), f, cursor, 51)
			require.NoError(t, err)
			name := sort.sort.String() + "/" + c.name
			if c.sorts {
				t.Run(name, func(t *testing.T) { // arch-test:serial — shares one seeded table
					plan := listPlan(t, tenant.ID(tid), "sql/receivables_list.sql", sort.statement, params)
					requireIndexWalk(t, plan, "idx_orders_receivables_customer", "", true)
				})
				continue
			}
			gate = append(gate, pgtest.SortGateRow{
				Name:      name,
				Statement: pgtest.ShippedStatement(t, "sql/receivables_list.sql", sort.statement),
				Named:     namedParams(params), Tenant: tid, Modes: []pgtest.PlanMode{pgtest.Custom},
				WantIndexes: []string{sort.index}, WantIndexCond: map[string]string{sort.index: sort.keyset}, MinRows: 1,
			})
		}
	}
	pgtest.SortGate(t, sharedPG.Pool(), gate)
}
