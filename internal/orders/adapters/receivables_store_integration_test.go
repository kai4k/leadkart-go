//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; seeding is a bounded loop of short txs.
// arch-test:sql-contract — the receivables list, the due-date extension and the reminder log on real Postgres under RLS.
// arch-test:raw-sql-justified — seeds 60,000 receivables in one statement as the schema owner (FK triggers off: the plan, not the
// invoice graph, is under test) for the list's plan gate.

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receivable"
)

// An invoice's due date lands on its receivable; the list is keyset on (due_on, document_id) under
// RLS; an extension rewrites only the receivable and leaves a history row; a reminder is logged.
func TestReceivableStore_ListExtendRemind(t *testing.T) {
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	store := adapters.NewReceivableStore(pool, tx)
	tid, other := tenant.ID(uuid.NewString()), tenant.ID(uuid.NewString())
	actor := membership.ID(uuid.NewString())
	invA := seedInvoiceGraph(t, tx, tid, actor)
	invB := seedInvoiceGraph(t, tx, tid, actor)
	seedInvoiceGraph(t, tx, other, actor)
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))

	page, err := store.ListOpen(ctx, tid, query.ReceivableFilter{}, pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Len(t, page, 2, "the other company's receivable is invisible")
	require.Equal(t, "2027-01-01", page[0].DueOn.Format(time.DateOnly), "the invoice's printed due date reached the projection")
	require.Positive(t, page[0].OutstandingPaise)

	first, err := store.ListOpen(ctx, tid, query.ReceivableFilter{}, pagination.Cursor{}, 1)
	require.NoError(t, err)
	require.Len(t, first, 1)
	rest, err := store.ListOpen(ctx, tid, query.ReceivableFilter{}, pagination.Cursor{SortValue: first[0].DueOn, ID: first[0].InvoiceID}, 10)
	require.NoError(t, err)
	require.Len(t, rest, 1)
	require.NotEqual(t, first[0].InvoiceID, rest[0].InvoiceID, "keyset paging moves past the cursor row")

	from := time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)
	late, err := store.ListOpen(ctx, tid, query.ReceivableFilter{DueFrom: &from}, pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Empty(t, late, "a due-date range excludes both rows")

	// extension
	policy := adapters.NewPolicyReplicaRepository(pool, tx)
	newID := func() string { return uuid.NewString() }
	change := command.NewChangeDueDateHandler(tx, store, policy, time.Now, newID)
	to := time.Date(2027, 3, 15, 0, 0, 0, 0, time.UTC)
	require.NoError(t, change.Handle(ctx, command.ChangeDueDateCommand{TenantID: tid, InvoiceID: invA.String(), DueOn: to, Reason: "customer asked", By: actor}))
	got, err := store.Get(ctx, tid, invA.String())
	require.NoError(t, err)
	require.Equal(t, "2027-03-15", got.DueOn.Format(time.DateOnly))
	inv, err := adapters.NewInvoiceRepository(pool, tx).GetByID(ctx, tid, invA)
	require.NoError(t, err)
	require.Equal(t, "2027-01-01", inv.DueOn().Format(time.DateOnly), "the printed due date never changes")
	require.ErrorIs(t, change.Handle(ctx, command.ChangeDueDateCommand{TenantID: tid, InvoiceID: invA.String(), DueOn: to, Reason: "again", By: actor}), receivable.ErrInvalid, "unchanged date")
	otherCtx := tenancy.WithID(t.Context(), tenancy.ID(other.String()))
	require.ErrorIs(t, change.Handle(otherCtx, command.ChangeDueDateCommand{TenantID: other, InvoiceID: invA.String(), DueOn: from, Reason: "x", By: actor}), receivable.ErrNotFound, "another company's invoice is not found")

	// reminder
	remind := command.NewLogReminderHandler(tx, store, time.Now, newID)
	_, err = remind.Handle(ctx, command.LogReminderCommand{TenantID: tid, InvoiceID: invB.String(), Channel: receivable.ChannelWhatsApp, Note: "sent link", By: actor})
	require.NoError(t, err)
	got, err = store.Get(ctx, tid, invB.String())
	require.NoError(t, err)
	require.NotNil(t, got.LastRemindedAt)
	log, err := store.Reminders(ctx, tid, invB.String())
	require.NoError(t, err)
	require.Len(t, log, 1)
	require.Equal(t, "whatsapp", log[0].Channel)

	_, err = remind.Handle(ctx, command.LogReminderCommand{TenantID: tid, InvoiceID: uuid.NewString(), Channel: receivable.ChannelCall, By: actor})
	require.ErrorIs(t, err, receivable.ErrNotFound)
}

// TestReceivablesList_UsesTheOpenDueIndex pins the plans of the receivables list as the reader runs it
// (custom, under RLS) for each filter shape; see the cases.
func TestReceivablesList_UsesTheOpenDueIndex(t *testing.T) {
	_, tid, today, customers := seedReceivableBook(t)
	// due more than 60 days ago (an ageing bucket) and overdue: each matches many pages of the company's
	// 667 open receivables (due over 400 days). A range that matches less than a page is read and sorted
	// whole by the planner's own choice (a few dozen rows), so the gate does not pin it.
	agedFrom, agedTo, yesterday := today.AddDate(0, 0, -300), today.AddDate(0, 0, -61), today.AddDate(0, 0, -1)

	// The shipped statement as the reader runs it: bound with the values the reader binds, planned custom
	// (the mode the reader sets). The company's open receivables, and a status or ageing range of them, walk
	// the open-due index in order from the keyset (an index boundary; the first page binds the low sentinel):
	// no Sort, no Seq Scan. One customer, or a rep's scope, reads the customer index and sorts that
	// customer's or scope's open receivables (a handful each): the open-due index does not lead with the customer.
	const keyset = "ROW(due_on, document_id) > ROW("
	cases := []struct {
		name   string
		filter query.ReceivableFilter
		cursor pagination.Cursor
		index  string
		sorts  bool
		also   []string
	}{
		{"the list as it opens", query.ReceivableFilter{}, pagination.Cursor{}, "idx_orders_receivables_tenant_open_due", false, nil},
		{"a later page", query.ReceivableFilter{}, pagination.Cursor{SortValue: today.AddDate(0, 0, -100), ID: uuid.NewString()}, "idx_orders_receivables_tenant_open_due", false, nil},
		{"an ageing bucket", query.ReceivableFilter{DueFrom: &agedFrom, DueTo: &agedTo}, pagination.Cursor{}, "idx_orders_receivables_tenant_open_due", false, nil},
		{"overdue", query.ReceivableFilter{DueTo: &yesterday}, pagination.Cursor{}, "idx_orders_receivables_tenant_open_due", false, nil},
		// the gaps: the open openings without a number have their own partial index (lane OA review N-2), walked
		// in order from the keyset, each probing its entry by its key (a bill, not a difference): the cost grows
		// with the few numberless openings, never with the company's whole receivables book
		{"the bills without a number", query.ReceivableFilter{MissingBillNumber: true}, pagination.Cursor{}, "idx_orders_receivables_opening_no_number", false, []string{"opening_receivables_pkey"}},
		{"a later page of them", query.ReceivableFilter{MissingBillNumber: true}, pagination.Cursor{SortValue: today.AddDate(0, 0, -250), ID: uuid.NewString()}, "idx_orders_receivables_opening_no_number", false, []string{"opening_receivables_pkey"}},
		{"one customer", query.ReceivableFilter{CustomerLeadID: customers[0]}, pagination.Cursor{}, "idx_orders_receivables_customer", true, nil},
		{"a rep's scope", query.ReceivableFilter{RestrictToLeads: true, LeadIDs: customers}, pagination.Cursor{}, "idx_orders_receivables_customer", true, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { // arch-test:serial — shares one seeded table
			params, err := adapters.ReceivablesPageParams(tenant.ID(tid), c.filter, c.cursor, 51)
			require.NoError(t, err)
			plan := listPlan(t, tenant.ID(tid), "sql/receivables_list.sql", "ListReceivablesPage", params)
			bound := keyset
			if c.sorts {
				bound = "" // the customer index holds no due date: the keyset filters the customer's rows
			}
			requireIndexWalk(t, plan, c.index, bound, c.sorts, c.also...)
		})
	}
}

// seedReceivableBook seeds the receivables book the list's plan gates read and returns the owner connection, the
// company under test, the seed's today and five of its customers.
//
// Realistic statistics (60 companies, 1,000 receivables each, a third of them paid: one company is a
// small part of the table, as in production), seeded as the schema owner with the foreign keys off (the
// plan, not the invoice graph, is under test) and given back after. With five companies a company was a
// fifth of the table, and once the statistics were gathered (as the owner, below) the generic plan's
// one-row estimate priced a scan of the whole table under a walk of the company's open receivables.
//
// The gate owns the statistics of every table the statement reads: the receivables and the opening entries
// (orders.opening_receivables, read by key for the numberless rows), beside a tail of 5,000 small companies,
// analysed by SeedTail and given back with their statistics. It once seeded no opening entry and passed only
// while that table had never been analysed (the 10-page default made a probe of its key cheapest); after any
// earlier gate gave the table back analysed and empty, a Seq Scan of no pages priced at 0 replaced the probe.
func seedReceivableBook(t *testing.T) (*pgx.Conn, string, time.Time, []string) {
	t.Helper()
	owner, err := pgx.Connect(t.Context(), sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(t.Context())) })
	tail := pgtest.Tail{Seed: "rl", From: 60, To: 5059, Each: 1, Like: pgtest.Company("rl", 0)}
	sharedPG.GiveBack(t,
		pgtest.Rows{Table: "orders.receivables", Where: "tenant_id IN (SELECT md5('rl' || g)::uuid FROM generate_series(0, 59) g)"},
		tail.Rows("orders.receivables"),
		pgtest.Rows{Table: "orders.opening_receivables", Where: "tenant_id IN (SELECT md5('rl' || g)::uuid FROM generate_series(0, 59) g)"},
		tail.Rows("orders.opening_receivables"))
	_, err = owner.Exec(t.Context(), `SET session_replication_role = replica`)
	require.NoError(t, err)
	_, err = owner.Exec(t.Context(), `INSERT INTO orders.receivables (tenant_id, invoice_id, order_id, customer_lead_id, invoice_number, issued_at,
			billed_paise, received_paise, credited_paise, outstanding_paise, updated_at, created_by_membership_id, due_on)
		SELECT md5('rl' || (g % 60))::uuid, gen_random_uuid(), gen_random_uuid(), md5('cl' || (g % 4000))::uuid, 'INV/' || g, now(),
		       1000, CASE WHEN g % 3 = 0 THEN 1000 ELSE 0 END, 0, CASE WHEN g % 3 = 0 THEN 0 ELSE 1000 END, now(), gen_random_uuid(), current_date + ((g % 400) - 300)
		FROM generate_series(1, 60000) g`)
	require.NoError(t, err)
	// Task 9 (review I1): each company also holds 5,000 opening receivables from its old books over the
	// same customers (about 25 a customer): one in ten an opening credit (an advance received), one in ten
	// paid, the rest open. Most customers then hold a credit: each page row reads its customer's credit to apply
	// (orders.customer_credit_to_apply_paise, after the LIMIT: a call per row, never part of the walk; its body is
	// planned on its partial indexes by TestOrdersCreditToApply_ReadsThePartialIndexes in common/pg).
	// One in five of each company's was imported without a number (lane OA): pages of them, so the gap list's walk is
	// pinned where it matters (fewer than a page are read and sorted whole, as a short range is).
	_, err = owner.Exec(t.Context(), `INSERT INTO orders.receivables (tenant_id, opening_receivable_id, customer_lead_id, invoice_number, issued_at,
			billed_paise, received_paise, credited_paise, outstanding_paise, updated_at, created_by_membership_id, due_on)
		SELECT md5('rl' || (g % 60))::uuid, gen_random_uuid(), md5('cl' || (g % 4000))::uuid, CASE WHEN (g / 60) % 5 = 2 THEN '' ELSE 'OLD-' || g END, now(),
		       CASE WHEN g % 10 = 0 THEN -300 ELSE 1000 END, CASE WHEN g % 10 = 5 THEN 1000 ELSE 0 END, 0,
		       CASE WHEN g % 10 = 0 THEN -300 WHEN g % 10 = 5 THEN 0 ELSE 1000 END, now(), gen_random_uuid(), current_date + ((g % 400) - 300)
		FROM generate_series(1, 300000) g`)
	require.NoError(t, err)
	seedOpeningEntries(t, owner, "rl", 60)
	// and analysed, as the owner: the application role does not own the tables, and PostgreSQL skips its
	// ANALYZE with only a warning, which leaves the plan to whatever statistics an earlier test left behind
	pgtest.SeedTail(t, owner, tail, "orders.receivables", "orders.opening_receivables")
	// the company rl1 (g % 60 = 1), its customers cl1, cl61, ... (g % 4000 for g = 1, 61, ...), and the seed's today
	var tid string
	var today time.Time
	require.NoError(t, owner.QueryRow(t.Context(), `SELECT md5('rl1')::uuid::text, current_date`).Scan(&tid, &today))
	rows, err := owner.Query(t.Context(), `SELECT md5('cl' || g)::uuid::text FROM unnest(ARRAY[1, 61, 121, 181, 241]) g`)
	require.NoError(t, err)
	customers, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	return owner, tid, today, customers
}

// seedOpeningEntries posts, through the owner's connection (session_replication_role = replica), the opening
// entry (orders.opening_receivables) of every opening receivable a plan gate seeded for the companies
// md5(seed || g), g in [0, companies): the projection never holds an opening row without its entry, so a gate
// that seeds the rows seeds the entries, and the statement's probe of an entry's key is planned on the table
// production has. Each entry takes its row's id, company, customer, number, due date and amount: an opening
// credit is an advance on account (no terms), the first numberless row of a customer is its ledger difference,
// the rest are bills of 30 days. The caller analyses the table (SeedTail) and gives it back.
func seedOpeningEntries(t *testing.T, owner *pgx.Conn, seed string, companies int) {
	t.Helper()
	_, err := owner.Exec(t.Context(), `INSERT INTO orders.opening_receivables (id, tenant_id, customer_lead_id, kind, number, bill_date, due_on,
			terms_days, open_paise, import_id, created_at, created_by_membership_id)
		SELECT r.opening_receivable_id, r.tenant_id, r.customer_lead_id,
		       CASE WHEN r.billed_paise < 0 THEN 'on_account'
		            WHEN r.invoice_number = '' AND row_number() OVER (PARTITION BY r.tenant_id, r.customer_lead_id
		                                                              ORDER BY r.invoice_number, r.due_on, r.document_id) = 1 THEN 'difference'
		            ELSE 'bill' END,
		       r.invoice_number, r.due_on - CASE WHEN r.billed_paise < 0 THEN 0 ELSE 30 END, r.due_on,
		       CASE WHEN r.billed_paise < 0 THEN 0 ELSE 30 END, r.billed_paise, gen_random_uuid(), now(), gen_random_uuid()
		FROM   orders.receivables r
		WHERE  r.tenant_id IN (SELECT md5($1::text || g)::uuid FROM generate_series(0, $2::int - 1) g)
		AND    r.opening_receivable_id IS NOT NULL`, seed, companies)
	require.NoError(t, err)
}
