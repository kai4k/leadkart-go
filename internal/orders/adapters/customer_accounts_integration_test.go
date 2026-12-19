//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; every call is a short transaction.
// arch-test:sql-contract — customer accounts, the credit exposure read and the credit gate on real Postgres under RLS.
// arch-test:raw-sql-justified — counts the append-only history and plans the SHIPPED exposure statement as the schema owner.

package adapters_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/messaging/messagingtest"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

func intPtr(v int) *int { return &v }

// An account is stored once a person sets something; every change appends a history row, a stale
// version is refused, and a customer nobody set anything for reads as all defaults.
func TestCustomerAccount_RoundTripHistoryAndVersion(t *testing.T) {
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewCustomerAccountRepository(pool, tx)
	tid := tenant.ID(uuid.NewString())
	lead := uuid.NewString()
	actor := membership.ID(uuid.NewString())
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))

	a, err := repo.GetByID(ctx, tid, lead)
	require.NoError(t, err)
	require.Zero(t, a.Version())
	require.Nil(t, a.TermsDays())

	change := func(expected int64, in customeraccount.ChangeInput) error {
		in.Reason, in.By, in.Now = "agreed", actor, time.Now()
		return repo.UpdateByID(ctx, tid, lead, expected, func(a *customeraccount.Account) (bool, error) {
			return true, a.Change(in)
		})
	}
	limit := int64(500_000)
	require.NoError(t, change(0, customeraccount.ChangeInput{TermsDays: intPtr(60), LimitPaise: &limit, Hold: customeraccount.HoldOn, HoldReason: "disputed"}))
	require.ErrorIs(t, change(0, customeraccount.ChangeInput{Hold: customeraccount.HoldAuto}), customeraccount.ErrVersionConflict)
	require.NoError(t, change(1, customeraccount.ChangeInput{Hold: customeraccount.HoldAuto}))

	a, err = repo.GetByID(ctx, tid, lead)
	require.NoError(t, err)
	require.EqualValues(t, 2, a.Version())
	require.Nil(t, a.TermsDays(), "null restores the company default")
	require.Equal(t, customeraccount.HoldAuto, a.Hold())

	// the other company's lead of the same id reads as defaults (RLS + the tenant predicate)
	other := tenant.ID(uuid.NewString())
	b, err := repo.GetByID(tenancy.WithID(t.Context(), tenancy.ID(other.String())), other, lead)
	require.NoError(t, err)
	require.Zero(t, b.Version())

	owner, err := pgx.Connect(t.Context(), sharedPG.OwnerDSN())
	require.NoError(t, err)
	defer func() { _ = owner.Close(context.WithoutCancel(t.Context())) }()
	var rows int
	require.NoError(t, owner.QueryRow(t.Context(), `SELECT count(*) FROM orders.customer_account_history WHERE tenant_id = $1 AND customer_lead_id = $2`, tid.String(), lead).Scan(&rows))
	require.Equal(t, 2, rows, "one history row per change")
}

// The exposure is what the customer owes now: the open receivables, their oldest due date, the part
// past a cutoff; nothing of another company.
func TestCustomerExposure_OpenReceivables(t *testing.T) {
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewCustomerAccountRepository(pool, tx)
	tid, other := tenant.ID(uuid.NewString()), tenant.ID(uuid.NewString())
	actor := membership.ID(uuid.NewString())
	invID := seedInvoiceGraph(t, tx, tid, actor)
	seedInvoiceGraph(t, tx, other, actor)
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	inv, err := adapters.NewInvoiceRepository(pool, tx).GetByID(ctx, tid, invID)
	require.NoError(t, err)
	o, err := adapters.NewOrderRepository(pool, tx).GetByID(ctx, tid, inv.OrderID())
	require.NoError(t, err)
	lead := o.CustomerLeadID().String()

	due := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC) // seedInvoiceGraph's invoices fall due on 2027-01-01
	ex, err := repo.Exposure(ctx, tid, lead, time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	require.Equal(t, inv.GrandTotalPaise(), ex.ReceivablePaise)
	require.Equal(t, ex.ReceivablePaise, ex.OverduePaise, "due before the cutoff")
	require.NotNil(t, ex.OldestDueOn)
	require.True(t, ex.OldestDueOn.Equal(due), "oldest due on %s", ex.OldestDueOn)
	require.Zero(t, ex.UnbilledPaise)

	ex, err = repo.Exposure(ctx, tid, lead, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	require.Zero(t, ex.OverduePaise, "not yet due at the cutoff")

	none, err := repo.Exposure(tenancy.WithID(t.Context(), tenancy.ID(other.String())), other, lead, time.Now())
	require.NoError(t, err)
	require.Zero(t, none.ReceivablePaise, "another company's customer of the same id owes nothing here")
}

// The Payments > Customers list (RCV-I12): who owes (their open receivables summed, the overdue part, the
// oldest due date) and who has an account, longest overdue first, then those who owe nothing; a lead
// scope narrows it; another company's rows never show.
func TestCustomerAccounts_ListOwingFirstThenAccountsOnly(t *testing.T) {
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewCustomerAccountRepository(pool, tx)
	tid, other := tenant.ID(uuid.NewString()), tenant.ID(uuid.NewString())
	actor := membership.ID(uuid.NewString())
	invID := seedInvoiceGraph(t, tx, tid, actor)
	seedInvoiceGraph(t, tx, other, actor)
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	inv, err := adapters.NewInvoiceRepository(pool, tx).GetByID(ctx, tid, invID)
	require.NoError(t, err)
	o, err := adapters.NewOrderRepository(pool, tx).GetByID(ctx, tid, inv.OrderID())
	require.NoError(t, err)
	owing := o.CustomerLeadID().String()

	quiet := uuid.NewString() // owes nothing, but the company set their terms
	require.NoError(t, repo.UpdateByID(ctx, tid, quiet, 0, func(a *customeraccount.Account) (bool, error) {
		return true, a.Change(customeraccount.ChangeInput{TermsDays: intPtr(45), Hold: customeraccount.HoldOn, HoldReason: "audit", Reason: "agreed", By: actor, Now: time.Now()})
	}))

	rows, err := repo.ListAccounts(ctx, tid, query.CustomerAccountFilter{OverdueBefore: time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)}, pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Len(t, rows, 2, "the owing customer and the account; nothing of the other company")
	require.Equal(t, owing, rows[0].CustomerLeadID, "who owes comes first")
	require.Equal(t, inv.GrandTotalPaise(), rows[0].OutstandingPaise)
	require.Equal(t, inv.GrandTotalPaise(), rows[0].OverduePaise, "due 2027-01-01, before the cutoff")
	require.NotNil(t, rows[0].OldestDueOn)
	require.Zero(t, rows[0].Version, "no account set")
	require.Equal(t, "auto", rows[0].Hold)
	require.Equal(t, quiet, rows[1].CustomerLeadID)
	require.Zero(t, rows[1].OutstandingPaise)
	require.Nil(t, rows[1].OldestDueOn)
	require.Equal(t, intPtr(45), rows[1].TermsDays)
	require.Equal(t, "on", rows[1].Hold)
	require.EqualValues(t, 1, rows[1].Version)

	// the keyset: the second page starts after the first row
	next, err := repo.ListAccounts(ctx, tid, query.CustomerAccountFilter{OverdueBefore: time.Now()},
		pagination.Cursor{SortValue: rows[0].SortDueOn, ID: rows[0].CustomerLeadID}, 10)
	require.NoError(t, err)
	require.Len(t, next, 1)
	require.Equal(t, quiet, next[0].CustomerLeadID)

	// a lead scope that holds only the quiet customer
	scoped, err := repo.ListAccounts(ctx, tid, query.CustomerAccountFilter{RestrictToLeads: true, LeadIDs: []string{quiet}, OverdueBefore: time.Now()}, pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Len(t, scoped, 1)
	require.Equal(t, quiet, scoped[0].CustomerLeadID)
}

// The customers list shows each customer's net balance and its credit to apply (plan 2 Task 11, F20): the open bills
// gross (overdue and the oldest due date bill-wise) less what stands to the customer's credit and is not yet applied.
// A customer who holds only an advance (a receipt on account) is listed, in credit; a receipt kept for an order (its
// token, pending) and a cancelled receipt are no credit, so a customer with only those is not listed. A lead scope
// narrows the credit arms too.
func TestCustomerAccountsList_NetBalanceAndCreditToApply(t *testing.T) {
	b := newMoneyBooks(t)
	owing, advance, earmarked, cancelled := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	postOpenings(t, adapters.NewOpeningReceivableRepository(b.pool, b.tx), b.tid, owing, openingAt{"2026-05-10", 80_000})
	b.addReceipt(b.newReceipt(owing, func(in *receipt.NewInput) { in.AmountPaise = 30_000 }))
	b.addReceipt(b.newReceipt(advance, func(in *receipt.NewInput) { in.AmountPaise = 5_000 }))
	o := b.newOrder(earmarked)
	b.addReceipt(b.newReceipt(earmarked, func(in *receipt.NewInput) { in.OrderID = o.ID().String() }))
	gone := b.newReceipt(cancelled, nil)
	b.addReceipt(gone)
	b.updateReceipt(gone, func(r *receipt.Receipt) error {
		return r.Cancel("entered twice", creditapplication.Author{MembershipID: b.actor}, b.actor, receipt.ForOrder{}, nowUTC())
	})
	today := date(t, "2026-06-20")

	rows, err := b.accounts().ListAccounts(b.ctx, b.tid, query.CustomerAccountFilter{OverdueBefore: today}, pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Len(t, rows, 2, "the owing customer and the one in credit; no credit is a pending token or a cancelled receipt")
	require.Equal(t, owing, rows[0].CustomerLeadID)
	require.Equal(t, int64(80_000-30_000), rows[0].OutstandingPaise, "the open bills less the credit to apply")
	require.Equal(t, int64(30_000), rows[0].CreditToApplyPaise)
	require.Equal(t, int64(80_000), rows[0].OverduePaise, "bill-wise: an unapplied advance clears no bill")
	require.Equal(t, "2026-05-10", rows[0].OldestDueOn.Format(time.DateOnly))
	require.Equal(t, advance, rows[1].CustomerLeadID, "who owes nothing sorts last")
	require.Equal(t, int64(-5_000), rows[1].OutstandingPaise)
	require.Equal(t, int64(5_000), rows[1].CreditToApplyPaise)
	require.Zero(t, rows[1].OverduePaise)
	require.Nil(t, rows[1].OldestDueOn)

	scoped, err := b.accounts().ListAccounts(b.ctx, b.tid, query.CustomerAccountFilter{RestrictToLeads: true, LeadIDs: []string{advance, earmarked}, OverdueBefore: today},
		pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Len(t, scoped, 1)
	require.Equal(t, advance, scoped[0].CustomerLeadID)
	require.Equal(t, int64(5_000), scoped[0].CreditToApplyPaise)
}

// The list's filters (ADR 0089): the stored hold, a bill past due, and a net balance over the limit that applies (the
// customer's own, else the company default; 0 is none). An advance comes off the balance before the limit is judged.
func TestCustomerAccounts_FiltersReturnExactlyTheirRows(t *testing.T) {
	b := newMoneyBooks(t)
	late, current, advanced, quiet := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	openings := adapters.NewOpeningReceivableRepository(b.pool, b.tx)
	postOpenings(t, openings, b.tid, late, openingAt{"2026-05-10", 80_000})
	postOpenings(t, openings, b.tid, current, openingAt{"2026-09-01", 80_000})
	postOpenings(t, openings, b.tid, advanced, openingAt{"2026-05-11", 80_000})
	b.addReceipt(b.newReceipt(advanced, func(in *receipt.NewInput) { in.AmountPaise = 70_000 }))
	set := func(lead string, limit *int64, hold customeraccount.Hold) {
		t.Helper()
		require.NoError(t, b.accounts().UpdateByID(b.ctx, b.tid, lead, 0, func(a *customeraccount.Account) (bool, error) {
			return true, a.Change(customeraccount.ChangeInput{LimitPaise: limit, Hold: hold, HoldReason: "audit", Reason: "agreed", By: b.actor, Now: nowUTC()})
		}))
	}
	own := int64(50_000)
	set(late, &own, customeraccount.HoldOn)
	set(advanced, &own, customeraccount.HoldAuto)
	set(quiet, nil, customeraccount.HoldOff)

	found := func(f query.CustomerAccountFilter) []string {
		t.Helper()
		f.OverdueBefore = date(t, "2026-06-20")
		rows, err := b.accounts().ListAccounts(b.ctx, b.tid, f, pagination.Cursor{}, 10)
		require.NoError(t, err)
		ids := []string{}
		for _, r := range rows {
			ids = append(ids, r.CustomerLeadID)
		}
		return ids
	}
	require.ElementsMatch(t, []string{late}, found(query.CustomerAccountFilter{Hold: "on"}))
	require.ElementsMatch(t, []string{current, advanced}, found(query.CustomerAccountFilter{Hold: "auto"}), "no account reads auto")
	require.ElementsMatch(t, []string{quiet}, found(query.CustomerAccountFilter{Hold: "off"}))
	require.ElementsMatch(t, []string{late, advanced}, found(query.CustomerAccountFilter{HasOverdue: true}))
	require.ElementsMatch(t, []string{late}, found(query.CustomerAccountFilter{OverLimit: true}), "no default limit: only an own limit can be passed")
	require.ElementsMatch(t, []string{late, current}, found(query.CustomerAccountFilter{OverLimit: true, DefaultLimitPaise: 60_000}))
	require.ElementsMatch(t, []string{late}, found(query.CustomerAccountFilter{OverLimit: true, DefaultLimitPaise: 60_000, HasOverdue: true}))
}

// The customers list aggregates the company's OPEN receivables only (the partial open-due index), never
// its invoice history, and reads the accounts by key: no Seq Scan under a custom or a generic plan. The customers who
// hold credit come from the two partial credit indexes (F20): receipts with money on account
// (idx_orders_receipts_customer_on_account) and receivables below zero (idx_orders_receivables_tenant_credits). Each
// page row's credit to apply is orders.customer_credit_to_apply_paise, called after the LIMIT; a SQL function with
// sub-selects is never inlined, so its body is planned here too, on this gate's statistics: both arms on their partial
// indexes, fixing the company and the customer.
func TestCustomerAccounts_ListUsesItsIndexesUnderCustomAndGenericPlans(t *testing.T) {
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	seeded := "tenant_id IN (SELECT md5('ca' || g)::uuid FROM generate_series(0, 4) g)"
	// beside the long tail of small companies a SaaS table holds (lane CR): 5,000 companies of one row of
	// each table, copied from company 0
	tables := []string{"orders.receivables", "orders.customer_accounts", "orders.receipts"}
	tail := pgtest.Tail{Seed: "ca", From: 5, To: 5004, Each: 1, Like: pgtest.Company("ca", 0)}
	var giveBack []pgtest.Rows
	for _, table := range tables {
		giveBack = append(giveBack, pgtest.Rows{Table: table, Where: seeded}, tail.Rows(table))
	}
	sharedPG.GiveBack(t, giveBack...)
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO orders.receivables (tenant_id, invoice_id, order_id, customer_lead_id, invoice_number, issued_at,
			billed_paise, received_paise, credited_paise, outstanding_paise, updated_at, created_by_membership_id, due_on)
		SELECT md5('ca' || (g % 5))::uuid, gen_random_uuid(), gen_random_uuid(), md5('cal' || (g % 4000))::uuid, 'INV/' || g, now(),
		       1000, CASE WHEN g % 10 = 0 THEN 0 ELSE 1000 END, 0, CASE WHEN g % 10 = 0 THEN 1000 ELSE 0 END, now(), gen_random_uuid(), current_date + (g % 90)
		FROM generate_series(1, 60000) g`)
	require.NoError(t, err)
	// Task 9 (review I1): 5,000 opening receivables a company from its old books over the same customers,
	// one in ten an opening credit, one in ten paid
	_, err = owner.Exec(ctx, `INSERT INTO orders.receivables (tenant_id, opening_receivable_id, customer_lead_id, invoice_number, issued_at,
			billed_paise, received_paise, credited_paise, outstanding_paise, updated_at, created_by_membership_id, due_on)
		SELECT md5('ca' || (g % 5))::uuid, gen_random_uuid(), md5('cal' || (g % 4000))::uuid, 'OLD-' || g, now(),
		       CASE WHEN g % 10 = 0 THEN -300 ELSE 1000 END, CASE WHEN g % 10 = 5 THEN 1000 ELSE 0 END, 0,
		       CASE WHEN g % 10 = 0 THEN -300 WHEN g % 10 = 5 THEN 0 ELSE 1000 END, now(), gen_random_uuid(), current_date + (g % 90) - 60
		FROM generate_series(1, 25000) g`)
	require.NoError(t, err)
	// 6,000 receipts a company over the same customers: one in ten with money on account, one in fifty cancelled, one in
	// fifty pending or held for an order (whole), the rest set against bills
	_, err = owner.Exec(ctx, `INSERT INTO orders.receipts (id, tenant_id, number_seq, customer_lead_id, amount_paise, method, received_on,
			on_account_paise, order_id, earmark, created_at, created_by_membership_id, cancelled_at, cancel_reason, cancelled_by_membership_id)
		SELECT gen_random_uuid(), md5('ca' || (g % 5))::uuid, g, md5('cal' || (g % 4000))::uuid, 100, 'neft', current_date - (g % 300),
		       CASE WHEN g % 10 = 0 OR g % 50 = 7 OR g % 50 IN (3, 28) THEN 100 ELSE 0 END,
		       CASE WHEN g % 50 IN (3, 28) THEN gen_random_uuid() END,
		       CASE WHEN g % 50 = 3 THEN 'held' WHEN g % 50 = 28 THEN 'pending' ELSE 'none' END,
		       now() - (g || ' minutes')::interval, gen_random_uuid(),
		       CASE WHEN g % 50 = 7 THEN now() END, CASE WHEN g % 50 = 7 THEN 'keyed twice' ELSE '' END, CASE WHEN g % 50 = 7 THEN gen_random_uuid() END
		FROM generate_series(1, 30000) g`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO orders.customer_accounts (tenant_id, customer_lead_id, terms_days, hold, version,
			created_by_membership_id, updated_by_membership_id, updated_at)
		SELECT md5('ca' || (g % 5))::uuid, md5('cal' || g)::uuid, 30, 'auto', 1, gen_random_uuid(), gen_random_uuid(), now()
		FROM generate_series(1, 2000) g`)
	require.NoError(t, err)
	pgtest.SeedTail(t, owner, tail, tables...) // and analysed
	var tid, customer, body string
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('ca1')::uuid::text, md5('cal1')::uuid::text`).Scan(&tid, &customer))
	require.NoError(t, owner.QueryRow(ctx, `SELECT prosrc FROM pg_proc WHERE oid = 'orders.customer_credit_to_apply_paise(uuid, uuid)'::regprocedure`).Scan(&body))
	body = regexp.MustCompile(`\bp_tenant\b`).ReplaceAllString(body, "$$1::uuid")
	body = regexp.MustCompile(`\bp_customer\b`).ReplaceAllString(body, "$$2::uuid")
	credit := pgtest.Statement{SQL: body}
	for mode, plan := range credit.PlanBoth(t, ordersPool(t), tid, tid, customer) {
		require.Equal(t, []string{"idx_orders_receipts_customer_on_account", "idx_orders_receivables_tenant_credits"}, pgtest.IndexNames(plan),
			"%s plan: the credit to apply reads another index:\n%s", mode, plan)
		require.NotContains(t, plan, `"Node Type": "Seq Scan"`, "%s plan: the credit to apply scans a table:\n%s", mode, plan)
	}

	// The exact index set of each mode and scope (review M2). The company: the open rows through tenant_open_due, the
	// accounts by key, the credit holders through the two partial credit indexes. A rep's scope under a custom plan
	// reads its open arm through idx_orders_receivables_customer: the scope's 40 customers' receivables (open, paid
	// and credits alike), bounded by the scope, rather than walking the company's open rows; a generic plan, which
	// cannot see the scope's size, walks tenant_open_due as the company does. Never the receipts' history indexes.
	company := []string{"customer_accounts_pkey", "idx_orders_receipts_customer_on_account", "idx_orders_receivables_tenant_credits",
		"idx_orders_receivables_tenant_open_due"}
	want := map[string][]string{
		"custom plan (restricted=false)":  company,
		"generic plan (restricted=false)": company,
		"custom plan (restricted=true)": {"customer_accounts_pkey", "idx_orders_receipts_customer_on_account", "idx_orders_receivables_customer",
			"idx_orders_receivables_tenant_credits"},
		"generic plan (restricted=true)": company,
	}
	st := pgtest.ShippedStatement(t, "sql/customer_accounts.sql", "ListCustomerAccountsPage")
	for _, restricted := range []bool{false, true} {
		leads := []string{}
		if restricted { // a rep's scope: 40 of the company's customers
			rows, err := owner.Query(ctx, `SELECT md5('cal' || (1 + 5 * k))::uuid::text FROM generate_series(0, 39) k`)
			require.NoError(t, err)
			leads, err = pgx.CollectRows(rows, pgx.RowTo[string])
			require.NoError(t, err)
		}
		args := st.Args(t, nil, map[string]any{"tenant_id": tid, "overdue_before": "2027-01-01", "restrict_leads": restricted, "lead_ids": leads,
			"cursor_due_on": "0001-01-01", "cursor_id": "00000000-0000-0000-0000-000000000000", "row_limit": 51})
		for mode, plan := range map[string]func(pgx.Tx) (string, error){
			"custom":  func(dbtx pgx.Tx) (string, error) { return st.Plan(ctx, dbtx, args...) },
			"generic": func(dbtx pgx.Tx) (string, error) { return st.GenericPlan(ctx, dbtx, args...) },
		} {
			what := fmt.Sprintf("%s plan (restricted=%v)", mode, restricted)
			dbtx, err := ordersPool(t).Begin(ctx)
			require.NoError(t, err)
			rlstest.SetSessionTenant(t, ctx, dbtx, tid)
			got, err := plan(dbtx)
			require.NoError(t, dbtx.Rollback(ctx))
			require.NoError(t, err)
			names := pgtest.IndexNames(got)
			require.Equal(t, want[what], names, "%s reads another index set:\n%s", what, got)
			require.NotContains(t, got, `"Node Type": "Seq Scan"`, "%s scans a table:\n%s", what, got)
		}
	}

	// Each filter is judged on the same reads: it drops rows of the page's aggregate and adds no index and no scan.
	for name, filter := range map[string]map[string]any{
		"hold":        {"hold": "on"},
		"has overdue": {"has_overdue": true},
		"over limit":  {"over_limit": true, "default_limit_paise": int64(500)},
	} {
		named := map[string]any{"tenant_id": tid, "overdue_before": "2027-01-01", "restrict_leads": false, "lead_ids": []string{},
			"cursor_due_on": "0001-01-01", "cursor_id": "00000000-0000-0000-0000-000000000000", "row_limit": 51}
		maps.Copy(named, filter)
		args := st.Args(t, nil, named)
		dbtx, err := ordersPool(t).Begin(ctx)
		require.NoError(t, err)
		rlstest.SetSessionTenant(t, ctx, dbtx, tid)
		got, err := st.Plan(ctx, dbtx, args...)
		require.NoError(t, dbtx.Rollback(ctx))
		require.NoError(t, err)
		require.Equal(t, company, pgtest.IndexNames(got), "filtered by %s reads another index set:\n%s", name, got)
		require.NotContains(t, got, `"Node Type": "Seq Scan"`, "filtered by %s scans a table:\n%s", name, got)
	}
}

// storeCreditPolicy writes the company's policy replica with the credit gate on.
func storeCreditPolicy(t *testing.T, tx *pg.Transactor, tid tenant.ID, limit int64) {
	t.Helper()
	pol := commercepolicy.Default()
	pol.Credit.Enabled, pol.Credit.Enforcement, pol.Credit.DefaultLimitPaise = true, commercepolicy.CreditBlock, limit
	repo := adapters.NewPolicyReplicaRepository(ordersPool(t), tx)
	stored, err := repo.StoreIfNewer(tenancy.WithID(t.Context(), tenancy.ID(tid.String())), tid, commercepolicy.Versioned{Version: 1, Policy: pol})
	require.NoError(t, err)
	require.True(t, stored)
}

// tokenPaidOrder stores a token-paid order of the customer for the credit gate to judge.
func tokenPaidOrder(t *testing.T, tx *pg.Transactor, tid tenant.ID, lead string, actor membership.ID) order.ID {
	t.Helper()
	o, err := order.New(order.NewInput{
		NumberSeq: nextDocSeq(), ID: order.ID(uuid.NewString()), TenantID: tid, ApprovedQuotationID: quotation.ID(uuid.NewString()),
		CustomerLeadID: quotation.CustomerLeadID(lead), ConfirmedItems: []quotation.LineItem{sampleLineItem()},
		CreatedByMembershipID: actor, Now: nowUTC(), TaxRule: gsttax.Sales{}, TaxBasis: quotationtest.Within,
	})
	require.NoError(t, err)
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	orders := adapters.NewOrderRepository(ordersPool(t), tx)
	require.NoError(t, tx.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error { return orders.Add(ctx, o) }))
	ref := storedToken(t, tid, o.ID())
	require.NoError(t, tx.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		return orders.UpdateByID(ctx, tid, o.ID(), func(x *order.Order) (bool, error) { return true, x.RecordToken(ref, actor, nowUTC()) })
	}))
	return o.ID()
}

// Two confirms of two orders of ONE customer, each alone within the limit and both together over it,
// run at the same time: the customer's money lock serialises them, so exactly one is confirmed and the
// other is held. Without the lock both read an exposure of nothing and both pass.
func TestConfirmOrder_ConcurrentConfirmsOfOneCustomerRespectTheLimit(t *testing.T) {
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	tid := tenant.ID(uuid.NewString())
	actor := membership.ID(uuid.NewString())
	lead := uuid.NewString()
	const limit = 100_000 // one order asks 69,500 (94,500 less its held token); two ask 139,000
	storeCreditPolicy(t, tx, tid, limit)
	orders := adapters.NewOrderRepository(pool, tx)
	accounts := adapters.NewCustomerAccountRepository(pool, tx)
	policy := adapters.NewPolicyReplicaRepository(pool, tx)
	confirm := command.NewConfirmOrderHandler(tx, orders, adapters.NewQuotationRepository(pool, tx), adapters.NewPaymentRepository(pool, tx), adapters.NewReceiptRepository(pool, tx), adapters.NewOrderMoney(pool, tx), adapters.NewOutboxEnqueuer(), accounts, accounts, policy, time.Now, uuid.NewString)

	ids := []order.ID{tokenPaidOrder(t, tx, tid, lead, actor), tokenPaidOrder(t, tx, tid, lead, actor)}
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	errs := make([]error, len(ids))
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = confirm.Handle(ctx, command.ConfirmOrderCommand{TenantID: tid, OrderID: id, ConfirmedByMembership: actor})
		}()
	}
	wg.Wait()

	held := 0
	for _, err := range errs {
		if err == nil {
			continue
		}
		var hold *command.CreditHoldError
		require.ErrorAs(t, err, &hold)
		require.Equal(t, []customeraccount.Reason{customeraccount.ReasonOverLimit}, hold.Reasons)
		held++
	}
	require.Equal(t, 1, held, "exactly one of the two confirms is held: %v", errs)
}

// The gate judges what is still unpaid of the order, read in the confirm's own transaction: an order paid
// in advance asks for no credit (RCV-I5). Unpaid but for its held token, the 94,500 order asks 69,500 and breaks a
// 60,000 limit; paid in full in advance (the rest by a cleared cheque), the same confirm goes through.
func TestConfirmOrder_AnAdvanceIsNotCredit(t *testing.T) {
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	tid := tenant.ID(uuid.NewString())
	actor := membership.ID(uuid.NewString())
	lead := uuid.NewString()
	storeCreditPolicy(t, tx, tid, 60_000)
	orders := adapters.NewOrderRepository(pool, tx)
	accounts := adapters.NewCustomerAccountRepository(pool, tx)
	payments := adapters.NewPaymentRepository(pool, tx)
	confirm := command.NewConfirmOrderHandler(tx, orders, adapters.NewQuotationRepository(pool, tx), payments, adapters.NewReceiptRepository(pool, tx), adapters.NewOrderMoney(pool, tx), adapters.NewOutboxEnqueuer(), accounts, accounts, adapters.NewPolicyReplicaRepository(pool, tx), time.Now, uuid.NewString)
	id := tokenPaidOrder(t, tx, tid, lead, actor)
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))

	_, err := confirm.Handle(ctx, command.ConfirmOrderCommand{TenantID: tid, OrderID: id, ConfirmedByMembership: actor})
	var hold *command.CreditHoldError
	require.ErrorAs(t, err, &hold, "unpaid, the order is over the limit")

	addPayment(t, payments, tid, id.String(), payment.KindFull, 94_500-tokenPaise, nowUTC()) // the rest paid in advance by a cleared cheque
	_, err = confirm.Handle(ctx, command.ConfirmOrderCommand{TenantID: tid, OrderID: id, ConfirmedByMembership: actor})
	require.NoError(t, err, "paid in advance, it asks for no credit")
}

// Plan 2 Task 12: the overdue hold counts the customer's credit to apply. An advance of 50,000 on account covers an
// overdue opening bill of 40,000 and the confirm goes through; it does not cover one of 60,000, and the hold answers the
// credit to apply (50,000) and the exposure net of it (60,000 − 50,000: the order itself is token_paid, not unbilled).
func TestConfirmOrder_OverdueHoldCountsCreditToApply(t *testing.T) {
	for _, c := range []struct {
		name    string
		overdue int64
		held    bool
	}{
		{"an overdue 40,000 within the 50,000 advance confirms", 40_000, false},
		{"an overdue 60,000 beyond the 50,000 advance holds", 60_000, true},
	} {
		// arch-test:serial — integration: each case writes its own company's books on the shared database
		t.Run(c.name, func(t *testing.T) {
			b := newMoneyBooks(t)
			storeCreditPolicy(t, b.tx, b.tid, 100_000_000) // the limit is out of the way; block_on_overdue is on by default
			lead := uuid.NewString()
			b.receiptWith(lead, 50_000, nil, 0)
			postOpening(t, b, lead, "OB-1", c.overdue) // due 2026-05-10: overdue
			o := b.newOrder(lead, b.tokenPaid)

			err := b.confirmOrder(b.tx, o)
			if !c.held {
				require.NoError(t, err)
				require.Equal(t, order.StateConfirmed, b.reload(o).State())
				return
			}
			var hold *command.CreditHoldError
			require.ErrorAs(t, err, &hold)
			require.Equal(t, []customeraccount.Reason{customeraccount.ReasonOverdue}, hold.Reasons)
			require.Equal(t, int64(50_000), hold.CreditToApplyPaise)
			require.Equal(t, c.overdue-50_000, hold.ExposurePaise, "the exposure is net of the credit to apply")
			require.Equal(t, order.StateTokenPaid, b.reload(o).State(), "a held confirm changes nothing")
		})
	}
}

// Plan 2 Task 12: the exposure on real books. Unbilled is each confirmed or packed order's total less its net payments
// and less the receipts it holds as its token; the credit to apply is orders.customer_credit_to_apply_paise (an advance
// on account); the open bills stay gross; TotalPaise nets the credit.
func TestCustomerExposure_NetsTheCreditToApplyAndTheHeldTokens(t *testing.T) {
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	confirmed, _ := b.heldTokenOn(b.newOrder(lead), b.confirmed)        // a token of 3,000 held
	packed, _ := b.heldTokenOn(b.newOrder(lead), b.confirmed, b.packed) // and another, packed since
	b.newOrder(lead, b.tokenPaid)                                       // token_paid by hand: not unbilled yet
	b.receiptWith(lead, 5_000, nil, 0)                                  // an advance on account
	postOpening(t, b, lead, "OB-1", 20_000)                             // an open bill, due 2026-05-10
	unbilled := confirmed.GrandTotalPaise() - 3_000 + packed.GrandTotalPaise() - 3_000

	ex, err := b.accounts().Exposure(b.ctx, b.tid, lead, b.today)
	require.NoError(t, err)
	require.Equal(t, int64(20_000), ex.ReceivablePaise, "the open bills, gross")
	require.Equal(t, int64(20_000), ex.OverduePaise, "bill-wise")
	require.Equal(t, unbilled, ex.UnbilledPaise, "each order less the token it holds")
	require.Equal(t, int64(5_000), ex.CreditToApplyPaise)
	require.Equal(t, 20_000+unbilled-5_000, ex.TotalPaise())
}

// The shipped exposure statement reads each part through its own index under a custom and a generic plan, with
// realistic statistics: 5 companies of 12,000 invoices, 5,000 openings, 8,000 orders, 6,000 orders in the open window
// and 8,000 receipts over 4,000 customers each, the orders' payments, the confirmed and packed orders' held tokens, beside
// a tail of 5,000 small companies (lane CR). Exact index sets (plan 2 Task 12): the open bills by the customer index; the
// unbilled orders by their partial index, each one's payments by the order key and its held token by
// idx_orders_receipts_order_amount (the held arm: an order's receipts, bounded by the order); the awaiting-receivable arm by its open-window index and each order's receivable
// by its invoice key. The credit to apply is orders.customer_credit_to_apply_paise; a SQL function with sub-selects is
// never inlined, so its body is planned here too, on this gate's statistics: both arms on their partial indexes.
func TestCustomerExposure_PlanGate(t *testing.T) {
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	seeded := "tenant_id IN (SELECT md5('ce' || g)::uuid FROM generate_series(0, 4) g)"
	// beside the long tail of small companies a SaaS table holds (lane CR): 5,000 companies of one row of
	// each table, copied from company 0
	tables := []string{"orders.receivables", "orders.orders", "orders.payments", "orders.receipts"}
	tail := pgtest.Tail{Seed: "ce", From: 5, To: 5004, Each: 1, Like: pgtest.Company("ce", 0)}
	var giveBack []pgtest.Rows
	for _, table := range tables {
		giveBack = append(giveBack, pgtest.Rows{Table: table, Where: seeded}, tail.Rows(table))
	}
	sharedPG.GiveBack(t, giveBack...)
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO orders.receivables (tenant_id, invoice_id, order_id, customer_lead_id, invoice_number, issued_at,
			billed_paise, received_paise, credited_paise, outstanding_paise, updated_at, created_by_membership_id, due_on)
		SELECT md5('ce' || (g % 5))::uuid, gen_random_uuid(), gen_random_uuid(), md5('cl' || (g % 4000))::uuid, 'INV/' || g, now(),
		       1000, CASE WHEN g % 3 = 0 THEN 1000 ELSE 0 END, 0, CASE WHEN g % 3 = 0 THEN 0 ELSE 1000 END, now(), gen_random_uuid(), current_date + (g % 90)
		FROM generate_series(1, 60000) g`)
	require.NoError(t, err)
	// Task 9 (review I1): 5,000 opening receivables a company from its old books over the same customers,
	// one in ten an opening credit, one in ten paid: the open ones are read with the invoices, by the customer index
	_, err = owner.Exec(ctx, `INSERT INTO orders.receivables (tenant_id, opening_receivable_id, customer_lead_id, invoice_number, issued_at,
			billed_paise, received_paise, credited_paise, outstanding_paise, updated_at, created_by_membership_id, due_on)
		SELECT md5('ce' || (g % 5))::uuid, gen_random_uuid(), md5('cl' || (g % 4000))::uuid, 'OLD-' || g, now(),
		       CASE WHEN g % 10 = 0 THEN -300 ELSE 1000 END, CASE WHEN g % 10 = 5 THEN 1000 ELSE 0 END, 0,
		       CASE WHEN g % 10 = 0 THEN -300 WHEN g % 10 = 5 THEN 0 ELSE 1000 END, now(), gen_random_uuid(), current_date + (g % 90) - 60
		FROM generate_series(1, 25000) g`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO orders.orders (id, tenant_id, approved_quotation_id, customer_lead_id, state, confirmed_items,
			subtotal_paise, tax_paise, grand_total_paise, created_at, created_by_membership_id, number_seq, seller_membership_id,
			company_state_code, place_of_supply, round_off_rule)
		SELECT gen_random_uuid(), md5('ce' || (g % 5))::uuid, gen_random_uuid(), md5('cl' || (g % 4000))::uuid,
		       (ARRAY['complete','complete','complete','complete','confirmed','packed','cancelled'])[1 + g % 7], '[]'::jsonb,
		       1000, 0, 1000, now(), gen_random_uuid(), g, gen_random_uuid(), '29', '29', false
		FROM generate_series(1, 40000) g`)
	require.NoError(t, err)
	// the open window (invoiced, dispatching, dispatched): 30,000 orders over the same companies and customers, half of them
	// with their receivable row, half awaiting it, so idx_orders_orders_customer_invoicing holds rows when the plan is taken
	_, err = owner.Exec(ctx, `INSERT INTO orders.orders (id, tenant_id, approved_quotation_id, customer_lead_id, state, confirmed_items,
			subtotal_paise, tax_paise, grand_total_paise, created_at, created_by_membership_id, number_seq, seller_membership_id,
			company_state_code, place_of_supply, round_off_rule, invoice_id)
		SELECT gen_random_uuid(), md5('ce' || (g % 5))::uuid, gen_random_uuid(), md5('cl' || (g % 4000))::uuid,
		       (ARRAY['invoiced','dispatching','dispatched'])[1 + g % 3], '[]'::jsonb,
		       1000, 0, 1000, now(), gen_random_uuid(), 40000 + g, gen_random_uuid(), '29', '29', false, md5('inv' || g)::uuid
		FROM generate_series(1, 30000) g`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO orders.receivables (tenant_id, invoice_id, order_id, customer_lead_id, invoice_number, issued_at,
			billed_paise, received_paise, credited_paise, outstanding_paise, updated_at, created_by_membership_id, due_on)
		SELECT md5('ce' || (g % 5))::uuid, md5('inv' || g)::uuid, gen_random_uuid(), md5('cl' || (g % 4000))::uuid, 'WIN-' || g, now(),
		       1000, 0, 0, 1000, now(), gen_random_uuid(), current_date + (g % 90)
		FROM generate_series(1, 30000) g WHERE g % 2 = 0`)
	require.NoError(t, err)
	// every order that was not cancelled was paid in full, once, by a cleared cheque (a full payment is a cheque
	// clearance's line): the unbilled part reads an order's payments, and the statistics of that table are this test's
	// own (a payments table an earlier test emptied and vacuumed makes a scan of it the cheapest plan)
	_, err = owner.Exec(ctx, `INSERT INTO orders.payments (id, tenant_id, order_id, kind, method, amount_paise, received_at, recorded_at, recorded_by_membership_id,
			cheque_id, cheque_presentation, customer_lead_id)
		SELECT gen_random_uuid(), o.tenant_id, o.id, 'full', 'cheque', o.grand_total_paise, now(), now(), gen_random_uuid(), gen_random_uuid(), 1, o.customer_lead_id
		FROM orders.orders o WHERE o.tenant_id IN (SELECT md5('ce' || g)::uuid FROM generate_series(0, 4) g) AND o.state <> 'cancelled'`)
	require.NoError(t, err)
	// 6,000 receipts a company over the same customers: one in ten with money on account, one in fifty cancelled, the
	// rest set against bills; and every other confirmed or packed order holds a token receipt (whole: on account = amount)
	_, err = owner.Exec(ctx, `INSERT INTO orders.receipts (id, tenant_id, number_seq, customer_lead_id, amount_paise, method, received_on,
			on_account_paise, created_at, created_by_membership_id, cancelled_at, cancel_reason, cancelled_by_membership_id)
		SELECT gen_random_uuid(), md5('ce' || (g % 5))::uuid, g, md5('cl' || (g % 4000))::uuid, 100, 'neft', current_date - (g % 300),
		       CASE WHEN g % 10 = 0 OR g % 50 = 7 THEN 100 ELSE 0 END, now() - (g || ' minutes')::interval, gen_random_uuid(),
		       CASE WHEN g % 50 = 7 THEN now() END, CASE WHEN g % 50 = 7 THEN 'keyed twice' ELSE '' END, CASE WHEN g % 50 = 7 THEN gen_random_uuid() END
		FROM generate_series(1, 30000) g`)
	require.NoError(t, err)
	_, err = owner.Exec(ctx, `INSERT INTO orders.receipts (id, tenant_id, number_seq, customer_lead_id, amount_paise, method, received_on,
			on_account_paise, order_id, earmark, created_at, created_by_membership_id)
		SELECT gen_random_uuid(), o.tenant_id, 100000 + o.number_seq, o.customer_lead_id, 300, 'upi', current_date, 300, o.id, 'held', now(), gen_random_uuid()
		FROM orders.orders o WHERE o.tenant_id IN (SELECT md5('ce' || g)::uuid FROM generate_series(0, 4) g)
		AND o.state IN ('confirmed', 'packed') AND o.number_seq % 2 = 0`)
	require.NoError(t, err)
	pgtest.SeedTail(t, owner, tail, tables...) // and analysed
	var tid, lead, body string
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('ce1')::uuid::text, md5('cl1')::uuid::text`).Scan(&tid, &lead))

	st := pgtest.ShippedStatement(t, "sql/customer_accounts.sql", "CustomerExposure")
	args := st.Args(t, nil, map[string]any{"tenant_id": tid, "customer_lead_id": lead, "overdue_before": "2027-01-01"})
	want := []string{"idx_orders_orders_customer_invoicing", "idx_orders_orders_customer_unbilled", "idx_orders_payments_tenant_order_received",
		"idx_orders_receipts_order_amount", "idx_orders_receivables_customer", "uq_orders_receivables_invoice"}
	for mode, plan := range st.PlanBoth(t, ordersPool(t), tid, args...) {
		require.Equal(t, want, pgtest.IndexNames(plan), "%s plan reads another index set:\n%s", mode, plan)
		require.NotContains(t, plan, `"Node Type": "Seq Scan"`, "%s plan scans a table:\n%s", mode, plan)
	}

	require.NoError(t, owner.QueryRow(ctx, `SELECT prosrc FROM pg_proc WHERE oid = 'orders.customer_credit_to_apply_paise(uuid, uuid)'::regprocedure`).Scan(&body))
	body = regexp.MustCompile(`\bp_tenant\b`).ReplaceAllString(body, "$$1::uuid")
	body = regexp.MustCompile(`\bp_customer\b`).ReplaceAllString(body, "$$2::uuid")
	credit := pgtest.Statement{SQL: body}
	for mode, plan := range credit.PlanBoth(t, ordersPool(t), tid, tid, lead) {
		require.Equal(t, []string{"idx_orders_receipts_customer_on_account", "idx_orders_receivables_tenant_credits"}, pgtest.IndexNames(plan),
			"%s plan: the credit to apply reads another index:\n%s", mode, plan)
		require.NotContains(t, plan, `"Node Type": "Seq Scan"`, "%s plan: the credit to apply scans a table:\n%s", mode, plan)
	}
}

// An import chunk's accounts land at version 1 with one "Imported" history row each, by a member or by
// LeadKart staff inside operator scope (no membership: the operator's person is the author); a later
// change by a member moves on from version 1. Joined to the caller's transaction, a failure later in it
// leaves no account.
func TestCustomerAccount_AddManyImported(t *testing.T) {
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewCustomerAccountRepository(pool, tx)
	tid := tenant.ID(uuid.NewString())
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	member, operator := membership.ID(uuid.NewString()), uuid.New()
	byMember, byOperator, rolledBack := uuid.NewString(), uuid.NewString(), uuid.NewString()
	now := time.Now().UTC().Truncate(time.Microsecond)
	limit := int64(2_500_000)

	a, err := customeraccount.NewImported(tid, byMember, intPtr(30), &limit, accountOrigin(t, "K-member"), member, uuid.Nil, now)
	require.NoError(t, err)
	b, err := customeraccount.NewImported(tid, byOperator, intPtr(0), nil, accountOrigin(t, "K-operator"), "", operator, now)
	require.NoError(t, err)
	require.NoError(t, repo.AddMany(ctx, tid, []*customeraccount.Account{a, b}))

	got, err := repo.GetByID(ctx, tid, byMember)
	require.NoError(t, err)
	require.EqualValues(t, 1, got.Version())
	require.Equal(t, 30, *got.TermsDays())
	require.Equal(t, limit, *got.LimitPaise())
	require.Equal(t, member, got.UpdatedBy())
	got, err = repo.GetByID(ctx, tid, byOperator)
	require.NoError(t, err)
	require.Equal(t, 0, *got.TermsDays())
	require.Nil(t, got.LimitPaise(), "no limit given: the company default")
	require.Empty(t, got.UpdatedBy(), "an operator import has no member author")

	// a member changes the operator-imported account afterwards
	require.NoError(t, repo.UpdateByID(ctx, tid, byOperator, 1, func(acc *customeraccount.Account) (bool, error) {
		return true, acc.Change(customeraccount.ChangeInput{TermsDays: intPtr(45), Hold: customeraccount.HoldAuto, Reason: "agreed", By: member, Now: now})
	}))

	// joined to a transaction that fails later: nothing stays
	boom := errors.New("later step failed")
	c, err := customeraccount.NewImported(tid, rolledBack, intPtr(15), nil, accountOrigin(t, "K-rolled"), member, uuid.Nil, now)
	require.NoError(t, err)
	err = tx.WithinTenantTx(ctx, tid.String(), func(ctx context.Context) error {
		if err := repo.AddMany(ctx, tid, []*customeraccount.Account{c}); err != nil {
			return err
		}
		return boom
	})
	require.ErrorIs(t, err, boom)
	got, err = repo.GetByID(ctx, tid, rolledBack)
	require.NoError(t, err)
	require.Zero(t, got.Version(), "the rolled-back account is not stored")

	owner, err := pgx.Connect(t.Context(), sharedPG.OwnerDSN())
	require.NoError(t, err)
	defer func() { _ = owner.Close(context.WithoutCancel(t.Context())) }()
	var imported, operatorRows, total int
	require.NoError(t, owner.QueryRow(t.Context(), `SELECT count(*) FILTER (WHERE reason = 'Imported' AND version = 1),
		count(*) FILTER (WHERE operator_person_id = $2 AND created_by_membership_id IS NULL), count(*)
		FROM orders.customer_account_history WHERE tenant_id = $1`, tid.String(), operator.String()).Scan(&imported, &operatorRows, &total))
	require.Equal(t, 2, imported, "one Imported history row per account")
	require.Equal(t, 1, operatorRows)
	require.Equal(t, 3, total, "plus the member's later change")
}

// An opening_bills import reads the terms its customers' accounts set, in one statement: an account
// that leaves its terms to the company default, a customer with no account and another company's
// account are not answered.
func TestCustomerAccount_ListTermsDays(t *testing.T) {
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewCustomerAccountRepository(pool, tx)
	tid, other := tenant.ID(uuid.NewString()), tenant.ID(uuid.NewString())
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	now := time.Now().UTC().Truncate(time.Microsecond)
	limit := int64(100)
	own, zero, limitOnly, none, foreign := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	add := func(tid tenant.ID, lead string, terms *int, limit *int64) {
		t.Helper()
		a, err := customeraccount.NewImported(tid, lead, terms, limit, accountOrigin(t, "K-"+lead), membership.ID(uuid.NewString()), uuid.Nil, now)
		require.NoError(t, err)
		require.NoError(t, repo.AddMany(tenancy.WithID(t.Context(), tenancy.ID(tid.String())), tid, []*customeraccount.Account{a}))
	}
	add(tid, own, intPtr(30), nil)
	add(tid, zero, intPtr(0), nil)
	add(tid, limitOnly, nil, &limit)
	add(other, foreign, intPtr(60), nil)

	got, err := repo.ListTermsDays(ctx, tid, []string{own, zero, limitOnly, none, foreign})
	require.NoError(t, err)
	require.Equal(t, map[string]int{own: 30, zero: 0}, got)

	empty, err := repo.ListTermsDays(ctx, tid, nil)
	require.NoError(t, err)
	require.Empty(t, empty)
}

// accountOrigin is the origin of a row of an import, keyed key.
func accountOrigin(t *testing.T, key string) bulkimport.Origin {
	t.Helper()
	o, err := bulkimport.NewOrigin(uuid.New(), key)
	require.NoError(t, err)
	return o
}

// A source key is on one account of a company: a second import landing it is ErrSourceKeyTaken and
// writes nothing (the chunk's other accounts included); another company may use the same key; the
// known keys answer the lead and the import that landed each, and nothing for a key not there.
func TestCustomerAccountRepository_SourceKeyIsUnique(t *testing.T) {
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewCustomerAccountRepository(pool, tx)
	tid, other := tenant.ID(uuid.NewString()), tenant.ID(uuid.NewString())
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	now := time.Now().UTC().Truncate(time.Microsecond)
	member := membership.ID(uuid.NewString())
	first, second, third := uuid.NewString(), uuid.NewString(), uuid.NewString()
	build := func(tid tenant.ID, lead, key string) *customeraccount.Account {
		t.Helper()
		a, err := customeraccount.NewImported(tid, lead, intPtr(30), nil, accountOrigin(t, key), member, uuid.Nil, now)
		require.NoError(t, err)
		return a
	}
	one := build(tid, first, "C1")
	require.NoError(t, repo.AddMany(ctx, tid, []*customeraccount.Account{one}))

	err := repo.AddMany(ctx, tid, []*customeraccount.Account{build(tid, second, "C2"), build(tid, third, "C1")})
	require.ErrorIs(t, err, customeraccount.ErrSourceKeyTaken)
	got, err := repo.GetByID(ctx, tid, second)
	require.NoError(t, err)
	require.Zero(t, got.Version(), "the chunk's other account is not stored")

	require.NoError(t, repo.AddMany(tenancy.WithID(t.Context(), tenancy.ID(other.String())), other,
		[]*customeraccount.Account{build(other, uuid.NewString(), "C1")}), "another company may use the key")

	known, err := repo.ListIDsBySourceKeys(ctx, tid, []string{"C1", "C2"})
	require.NoError(t, err)
	require.Len(t, known, 1)
	require.Equal(t, first, known["C1"].RecordID)
	require.Equal(t, one.Origin().ImportID, known["C1"].ImportID)

	// A customer that has an account (the primary key, not the source key) is its own sentinel.
	err = repo.AddMany(ctx, tid, []*customeraccount.Account{build(tid, first, "C9")})
	require.ErrorIs(t, err, customeraccount.ErrAccountExists)
	require.NotErrorIs(t, err, customeraccount.ErrSourceKeyTaken)

	have, err := repo.ListLeadIDsWithAccount(ctx, tid, []string{first, second})
	require.NoError(t, err)
	require.Equal(t, map[string]bool{first: true}, have, "only the customer with an account")
	other2, err := repo.ListLeadIDsWithAccount(tenancy.WithID(t.Context(), tenancy.ID(other.String())), other, []string{first})
	require.NoError(t, err)
	require.Empty(t, other2, "another company's accounts are not seen")
}

// A customer is registered when an account is stored for them, not when an update merely ran: a
// function that answers "persist" without changing anything stores nothing and announces nothing.
func TestCustomerAccount_RegisteredOnlyWhenStored(t *testing.T) {
	pool := ordersPool(t)
	repo := adapters.NewCustomerAccountRepository(pool, pg.NewTransactor(pool))
	tid := tenant.ID(uuid.NewString())
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	lead := uuid.NewString()
	registered := func() int {
		n := 0
		for _, row := range messagingtest.DrainOutbox(t.Context(), t, pool) {
			if row.Message.Metadata.Get(messaging.HeaderEventType) == integrationevents.TopicCustomerAccountsRegisteredV1 &&
				strings.Contains(string(row.Message.Payload), tid.String()) {
				n++
			}
		}
		return n
	}

	require.NoError(t, repo.UpdateByID(ctx, tid, lead, -1, func(*customeraccount.Account) (bool, error) { return true, nil }))
	require.Zero(t, registered(), "nothing was stored, nothing was registered")

	ten := 10
	require.NoError(t, repo.UpdateByID(ctx, tid, lead, -1, func(a *customeraccount.Account) (bool, error) {
		return true, a.Change(customeraccount.ChangeInput{TermsDays: &ten, Hold: customeraccount.HoldAuto, Reason: "set",
			By: membership.ID(uuid.NewString()), Now: time.Now().UTC()})
	}))
	require.Equal(t, 1, registered())
}
