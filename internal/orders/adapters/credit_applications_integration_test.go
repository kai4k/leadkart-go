//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer, whose startup
// is bounded in TestMain.
// arch-test:sql-contract — credit applications, the receivables they move and the balances an application write
// checks, on real Postgres under RLS.
// arch-test:raw-sql-justified — reads a receivable's columns as the schema owner (no repository reads applied_in or
// applied_out), and the plan gate seeds documents, applications and advance refunds in one statement each as the schema
// owner (foreign keys off: the plan, not the document graph, is under test) and plans the SHIPPED statement text.

package adapters_test

import (
	"context"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

func (b moneyBooks) applications() *adapters.CreditApplicationRepository {
	return adapters.NewCreditApplicationRepository(b.pool, b.tx)
}

// postOnAccount posts an on-account opening of the customer (an opening credit of open, below zero).
func postOnAccount(t *testing.T, b moneyBooks, lead string, open int64) string {
	t.Helper()
	o, err := openingreceivable.New(openingreceivable.NewInput{
		ID: openingreceivable.ID(uuid.NewString()), TenantID: b.tid, CustomerLeadID: lead, Kind: openingreceivable.KindOnAccount,
		Number: "OA-1", BillDate: date(t, "2026-04-01"), OpenPaise: open, ImportID: uuid.NewString(), Actor: b.actor, Now: nowUTC(),
	})
	require.NoError(t, err)
	require.NoError(t, adapters.NewOpeningReceivableRepository(b.pool, b.tx).AddMany(b.ctx, b.tid, []*openingreceivable.OpeningReceivable{o}))
	return o.ID().String()
}

// batch is the applications of one source of the customer, by the test's member, applied today.
func (b moneyBooks) batch(lead string, kind creditapplication.SourceKind, source string, lines ...creditapplication.Line) *creditapplication.Batch {
	b.t.Helper()
	out, err := creditapplication.NewBatch(creditapplication.NewInput{TenantID: b.tid, PartyID: lead, SourceKind: kind, SourceID: source,
		AppliedOn: b.today, Lines: lines, Author: creditapplication.Author{MembershipID: b.actor}, Now: nowUTC(),
		NewID: func() creditapplication.ID { return creditapplication.ID(uuid.NewString()) }})
	require.NoError(b.t, err)
	return out
}

func (b moneyBooks) addApplications(lead string, batch *creditapplication.Batch) error {
	return b.underMoneyLock(lead, func(ctx context.Context) error { return b.applications().Add(ctx, batch) })
}

// An opening credit of 5,000 applied 3,000 to an invoice: the opening's receivable has 3,000 applied out and owes
// -2,000; the invoice's has 3,000 applied in and owes 3,000 less. The application's reversal puts both back. The write is
// refused outside a transaction and without the customer's money lock; a second reversal of one application is
// ErrAlreadyReversed. GetByID answers the reversal's id; the source's live applications are the unreversed ones.
func TestCreditApplicationRepo_RefreshesSourceAndTargets(t *testing.T) {
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	_, inv := b.invoicedAndOpen(lead)
	billed := b.receivableOf(inv.ID().String()).outstanding
	opening := postOnAccount(t, b, lead, -5_000)
	require.EqualValues(t, -5_000, b.receivableOf(opening).outstanding)

	apply := b.batch(lead, creditapplication.SourceOpening, opening,
		creditapplication.Line{TargetKind: creditapplication.TargetInvoice, TargetID: inv.ID().String(), AmountPaise: 3_000})
	require.ErrorIs(t, b.applications().Add(b.ctx, apply), adapters.ErrNoTx)
	require.ErrorIs(t, b.withoutMoneyLock(func(ctx context.Context) error { return b.applications().Add(ctx, apply) }), adapters.ErrMoneyLockNotHeld)
	require.NoError(t, b.addApplications(lead, apply))
	require.Equal(t, receivableColumns{appliedOut: 3_000, outstanding: -2_000}, b.receivableOf(opening))
	require.Equal(t, receivableColumns{appliedIn: tokenPaise + 3_000, outstanding: billed - 3_000}, b.receivableOf(inv.ID().String()))

	of, err := b.applications().GetByID(b.ctx, b.tid, apply.Applications()[0].ID())
	require.NoError(t, err)
	require.Empty(t, of.ReversedByID())
	require.Equal(t, apply.Applications()[0].AppliedOn(), of.AppliedOn())
	require.Equal(t, creditapplication.Author{MembershipID: b.actor}, of.Author())
	live, err := b.applications().ListLiveBySource(b.ctx, b.tid, opening)
	require.NoError(t, err)
	require.Len(t, live, 1)
	require.Equal(t, of.ID(), live[0].ID())

	rev, err := creditapplication.NewReversal(of, "wrong bill", creditapplication.Author{OperatorPersonID: uuid.NewString()}, b.today,
		nowUTC().Add(time.Hour), creditapplication.ID(uuid.NewString()))
	require.NoError(t, err)
	require.NoError(t, b.addApplications(lead, rev))
	require.Equal(t, receivableColumns{outstanding: -5_000}, b.receivableOf(opening))
	require.Equal(t, receivableColumns{appliedIn: tokenPaise, outstanding: billed}, b.receivableOf(inv.ID().String()))

	reversed, err := b.applications().GetByID(b.ctx, b.tid, of.ID())
	require.NoError(t, err)
	require.Equal(t, rev.Applications()[0].ID(), reversed.ReversedByID())
	gotRev, err := b.applications().GetByID(b.ctx, b.tid, rev.Applications()[0].ID())
	require.NoError(t, err)
	require.Equal(t, of.ID(), gotRev.ReversesID())
	require.Equal(t, "wrong bill", gotRev.Reason())
	live, err = b.applications().ListLiveBySource(b.ctx, b.tid, opening)
	require.NoError(t, err)
	require.Empty(t, live)

	again, err := creditapplication.NewReversal(of, "twice", creditapplication.Author{MembershipID: b.actor}, b.today, nowUTC().Add(2*time.Hour),
		creditapplication.ID(uuid.NewString()))
	require.NoError(t, err, "a stale read lets the domain build it; the unique key refuses it")
	require.ErrorIs(t, b.addApplications(lead, again), creditapplication.ErrAlreadyReversed)
	_, err = b.applications().GetByID(b.ctx, b.tid, again.Applications()[0].ID())
	require.ErrorIs(t, err, creditapplication.ErrNotFound)
	require.Equal(t, receivableColumns{appliedIn: tokenPaise, outstanding: billed}, b.receivableOf(inv.ID().String()), "the refused write moved nothing")
}

// A source undone whole (a receipt cancelled) writes its reversals as one batch: every live application reversed in
// one insert, the documents they name recomputed once.
func TestCreditApplicationRepo_ReversalsOfOneSourceInOneBatch(t *testing.T) {
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	_, inv := b.invoicedAndOpen(lead)
	billed := b.receivableOf(inv.ID().String()).outstanding
	opening := postOnAccount(t, b, lead, -5_000)
	for _, amount := range []int64{1_000, 2_000} {
		require.NoError(t, b.addApplications(lead, b.batch(lead, creditapplication.SourceOpening, opening,
			creditapplication.Line{TargetKind: creditapplication.TargetInvoice, TargetID: inv.ID().String(), AmountPaise: amount})))
	}
	require.Equal(t, receivableColumns{appliedOut: 3_000, outstanding: -2_000}, b.receivableOf(opening))
	live, err := b.applications().ListLiveBySource(b.ctx, b.tid, opening)
	require.NoError(t, err)
	require.Len(t, live, 2)

	rev, err := creditapplication.NewReversals(live, "entered by mistake", creditapplication.Author{MembershipID: b.actor}, b.today,
		nowUTC().Add(time.Hour), func() creditapplication.ID { return creditapplication.ID(uuid.NewString()) })
	require.NoError(t, err)
	require.NoError(t, b.addApplications(lead, rev))
	require.Equal(t, receivableColumns{outstanding: -5_000}, b.receivableOf(opening))
	require.Equal(t, receivableColumns{appliedIn: tokenPaise, outstanding: billed}, b.receivableOf(inv.ID().String()))
	live, err = b.applications().ListLiveBySource(b.ctx, b.tid, opening)
	require.NoError(t, err)
	require.Empty(t, live)
}

// An invoice as the source: 1,000 of an invoice's credit applied to an opening of the same customer. The invoice's
// receivable has 1,000 applied out and owes 1,000 more (billed - received - credited - written off + charges + applied
// out); the opening has 1,000 applied in and owes 1,000 less. The reversal puts both back.
func TestCreditApplicationRepo_InvoiceSourceMovesItsAppliedOut(t *testing.T) {
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	_, inv := b.invoicedAndOpen(lead)
	billed := b.receivableOf(inv.ID().String()).outstanding
	opening := postOpening(t, b, lead, "OB-7", 50_000)

	apply := b.batch(lead, creditapplication.SourceInvoice, inv.ID().String(),
		creditapplication.Line{TargetKind: creditapplication.TargetOpening, TargetID: opening, AmountPaise: 1_000})
	require.NoError(t, b.addApplications(lead, apply))
	require.Equal(t, receivableColumns{appliedIn: tokenPaise, appliedOut: 1_000, outstanding: billed + 1_000}, b.receivableOf(inv.ID().String()))
	require.Equal(t, receivableColumns{appliedIn: 1_000, outstanding: 49_000}, b.receivableOf(opening))
	requireSingleReadAddsUp(t, b, inv.ID().String(), singleReadSettlement{appliedIn: tokenPaise, appliedOut: 1_000, outstanding: billed + 1_000})

	of, err := b.applications().GetByID(b.ctx, b.tid, apply.Applications()[0].ID())
	require.NoError(t, err)
	rev, err := creditapplication.NewReversal(of, "wrong bill", creditapplication.Author{MembershipID: b.actor}, b.today,
		nowUTC().Add(time.Hour), creditapplication.ID(uuid.NewString()))
	require.NoError(t, err)
	require.NoError(t, b.addApplications(lead, rev))
	require.Equal(t, receivableColumns{appliedIn: tokenPaise, outstanding: billed}, b.receivableOf(inv.ID().String()))
	require.Equal(t, receivableColumns{outstanding: 50_000}, b.receivableOf(opening))
}

// A receipt's money is no receivable: applications from a receipt recompute their targets only, an invoice (by its
// order) and an opening, one statement each.
func TestCreditApplicationRepo_ReceiptSourceRefreshesOnlyTargets(t *testing.T) {
	b, counter := tracedMoneyBooks(t)
	lead := uuid.NewString()
	_, inv := b.invoicedAndOpen(lead)
	billed := b.receivableOf(inv.ID().String()).outstanding
	opening := postOpening(t, b, lead, "OB-9", 50_000)
	rc := b.newReceipt(lead, func(in *receipt.NewInput) { in.AppliedPaise = 3_000 })
	b.addReceipt(rc)

	counter.Reset()
	require.NoError(t, b.addApplications(lead, b.batch(lead, creditapplication.SourceReceipt, rc.ID().String(),
		creditapplication.Line{TargetKind: creditapplication.TargetInvoice, TargetID: inv.ID().String(), AmountPaise: 2_000},
		creditapplication.Line{TargetKind: creditapplication.TargetOpening, TargetID: opening, AmountPaise: 1_000})))
	counts := counter.Counts()
	require.Equal(t, 1, counts["InsertCreditApplications"])
	require.Equal(t, 1, counts["ListOrdersOfInvoices"])
	require.Equal(t, 1, counts["RefreshReceivable"], "the invoice, by its order")
	require.Equal(t, 1, counts["RefreshOpeningReceivable"], "the opening")
	require.Zero(t, counts["MoneyLockHeld"], "the MoneyLocker's lock is known without pg_locks")
	require.Equal(t, receivableColumns{appliedIn: tokenPaise + 2_000, outstanding: billed - 2_000}, b.receivableOf(inv.ID().String()))
	require.Equal(t, receivableColumns{appliedIn: 1_000, outstanding: 49_000}, b.receivableOf(opening))
}

// One write of three applications is one orders.credit_applied.v1, its items in the order the write named them; its
// reversal one orders.credit_application_reversed.v1.
func TestCreditApplicationRepo_OneOutboxRowPerBatch(t *testing.T) {
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	_, inv := b.invoicedAndOpen(lead)
	o1, o2 := postOpening(t, b, lead, "OB-1", 10_000), postOpening(t, b, lead, "OB-2", 10_000)
	rc := b.newReceipt(lead, func(in *receipt.NewInput) { in.AppliedPaise = 3_000 })
	b.addReceipt(rc)
	apply := b.batch(lead, creditapplication.SourceReceipt, rc.ID().String(),
		creditapplication.Line{TargetKind: creditapplication.TargetOpening, TargetID: o2, AmountPaise: 1_000},
		creditapplication.Line{TargetKind: creditapplication.TargetInvoice, TargetID: inv.ID().String(), AmountPaise: 1_000},
		creditapplication.Line{TargetKind: creditapplication.TargetOpening, TargetID: o1, AmountPaise: 1_000})
	require.NoError(t, b.addApplications(lead, apply))

	var applied []integrationevents.CreditAppliedV1
	for _, e := range ordersOutboxOf[integrationevents.CreditAppliedV1](t, b.tid) {
		if e.SourceID == rc.ID().String() { // the invoice's money step applied its held token in a write of its own
			applied = append(applied, e)
		}
	}
	require.Len(t, applied, 1, "one event per write")
	require.Equal(t, lead, applied[0].CustomerLeadID)
	var targets []string
	for _, it := range applied[0].Items {
		targets = append(targets, it.TargetID)
	}
	require.Equal(t, []string{o2, inv.ID().String(), o1}, targets)

	rev, err := creditapplication.NewReversal(apply.Applications()[1], "wrong bill", creditapplication.Author{MembershipID: b.actor}, b.today,
		nowUTC().Add(time.Hour), creditapplication.ID(uuid.NewString()))
	require.NoError(t, err)
	require.NoError(t, b.addApplications(lead, rev))
	reversed := ordersOutboxOf[integrationevents.CreditApplicationReversedV1](t, b.tid)
	require.Len(t, reversed, 1)
	require.Equal(t, apply.Applications()[1].ID().String(), reversed[0].ApplicationID)
}

// The balances of the documents an application write names: an invoice issued at 20:00 UTC on 14 December is dated 15
// December at the offset the writer passes (+05:30); an opening is dated by its bill date, and an on-account opening is no target
// (OnAccount). An invoice issued whose receivable has not opened yet is answered ReceivableOpening, owing 0, dated and
// of its order's customer (receivable_opening, never "not found"). An unknown or malformed ref is absent, and so is an
// invoice's id named as an opening.
func TestBalances_DatesAndOnAccount(t *testing.T) {
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	o, inv := b.invoicedAt(lead, time.Date(2026, 12, 14, 20, 0, 0, 0, time.UTC))
	require.NoError(t, b.openReceivable(b.tx, o, inv))
	bill := postOpening(t, b, lead, "OB-3", 7_000)
	onAccount := postOnAccount(t, b, lead, -2_000)
	_, issued := b.invoicedAt(lead, time.Date(2026, 12, 14, 20, 0, 0, 0, time.UTC)) // its receivable not opened

	refs := []creditapplication.DocRef{
		{Kind: creditapplication.TargetInvoice, ID: inv.ID().String()}, {Kind: creditapplication.TargetOpening, ID: bill},
		{Kind: creditapplication.TargetOpening, ID: onAccount}, {Kind: creditapplication.TargetOpening, ID: inv.ID().String()},
		{Kind: creditapplication.TargetInvoice, ID: uuid.NewString()}, {Kind: creditapplication.TargetInvoice, ID: "not-a-uuid"},
		{Kind: creditapplication.TargetInvoice, ID: issued.ID().String()}, {Kind: creditapplication.TargetOpening, ID: issued.ID().String()},
	}
	var got map[creditapplication.DocRef]creditapplication.Balance
	require.NoError(t, b.underMoneyLock(lead, func(ctx context.Context) error {
		var err error
		got, err = adapters.NewCreditBalances(b.pool, b.tx).Balances(ctx, b.tid, 330, refs) // the company's +05:30
		return err
	}))
	require.Equal(t, map[creditapplication.DocRef]creditapplication.Balance{
		refs[0]: {Ref: refs[0], PartyID: lead, DocumentDate: date(t, "2026-12-15"), OutstandingPaise: o.Totals().GrandTotalPaise - tokenPaise},
		refs[1]: {Ref: refs[1], PartyID: lead, DocumentDate: date(t, "2026-04-10"), OutstandingPaise: 7_000},
		refs[2]: {Ref: refs[2], PartyID: lead, DocumentDate: date(t, "2026-04-01"), OutstandingPaise: -2_000, OnAccount: true},
		refs[6]: {Ref: refs[6], PartyID: lead, DocumentDate: date(t, "2026-12-15"), ReceivableOpening: true},
	}, got)
}

// requireOnlyThroughIndexes requires every read of table in the plan to be through one of want (an Index Scan, forward
// or backward, or an Index Only Scan) with its Index Cond fixing tenant_id and that index's column (want's value) by a
// scalar equality, every index of want read, and no Seq Scan or Sort anywhere in the plan.
func requireOnlyThroughIndexes(t *testing.T, plan, what, table string, want map[string]string) {
	t.Helper()
	seen := map[string]bool{}
	pgtest.ParsePlan(t, plan).Walk(func(n pgtest.PlanNode) {
		require.NotContains(t, []string{"Seq Scan", "Sort", "Incremental Sort"}, n.NodeType, "%s: %s of %s:\n%s", what, n.NodeType, n.Relation, plan)
		if n.Relation != table {
			return
		}
		col, ok := want[n.IndexName]
		require.True(t, ok, "%s reads %s by %s %q:\n%s", what, table, n.NodeType, n.IndexName, plan)
		require.Contains(t, []string{"Index Scan", "Index Only Scan"}, n.NodeType, "%s walks %s by %s:\n%s", what, n.IndexName, n.NodeType, plan)
		require.Regexp(t, `\btenant_id = .*\b`+col+` = [^A]`, n.IndexCond, "%s walks %s without fixing tenant_id and %s:\n%s", what, n.IndexName, col, plan)
		seen[n.IndexName] = true
	})
	for name := range want {
		require.True(t, seen[name], "%s never reads %s through %s:\n%s", what, table, name, plan)
	}
}

// The reads this task adds walk their indexes under a custom and a generic plan, with realistic statistics (5
// companies of 6,000 applications, 6,000 invoices and their receivables, 6,000 openings and theirs, 6,000 advance
// refunds, a reversal on every tenth entry), beside a tail of 5,000 small companies:
//   - both refreshes read a document's applications through idx_orders_credit_apps_target and _source, fixing the
//     company and the document (the laterals ai and ao), never the company's applications;
//   - the invoice's refresh reads its order's payments, write-offs, cheque allocations (each cheque by cheques_pkey)
//     and charged returns, and its credit notes, through their per-document indexes (30,000 rows a table), never the
//     company's: the allocations through idx_orders_cheque_allocations_order, not cheque_allocations_pkey with the
//     order as a non-leading condition;
//   - the balance read probes the projection's key and the opening's key per document named (and, for an invoice
//     whose receivable has not opened, the invoice's and its order's keys), the orders of the invoices named their
//     key, never a scan;
//   - an application and an advance refund by key probe their reversal by the reverses key; a source's live
//     applications walk idx_orders_credit_apps_source backward (oldest first, no sort); a receipt's refunds
//     idx_orders_advance_refunds_receipt backward, an order's idx_orders_advance_refunds_order.
func TestCreditReads_UseTheirIndexesUnderCustomAndGenericPlans(t *testing.T) {
	ctx := t.Context()
	const seed = "crg"
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	// every table the gated statements read, so the gate plans on its own statistics whatever ran before it (the
	// orders were once left out: the invoice refresh joins its order, and after another gate gave orders.orders back
	// analysed and empty, its custom plan read the order by a Seq Scan of no pages)
	tables := []string{"orders.credit_applications", "orders.advance_refunds", "orders.receivables", "orders.opening_receivables", "orders.invoices",
		"orders.orders", "orders.payments", "orders.credit_notes", "orders.write_offs", "orders.cheques", "orders.cheque_allocations", "orders.cheque_returns"}
	tail := pgtest.Tail{Seed: seed, From: 5, To: 5004, Each: 1, Like: pgtest.Company(seed, 0)}
	var give []pgtest.Rows
	for _, table := range tables {
		give = append(give, pgtest.Rows{Table: table, Where: `tenant_id IN (SELECT md5($1::text || g)::uuid FROM generate_series(0, 4) g)`, Args: []any{seed}},
			tail.Rows(table))
	}
	sharedPG.GiveBack(t, give...)
	_, err = owner.Exec(ctx, `SET session_replication_role = replica`)
	require.NoError(t, err)
	// document g is company g % 5's, of customer md5(seed || 'c' || g % 400): invoice md5(seed || 'inv' || g) of order
	// md5(seed || 'ord' || g) and its receivable; opening md5(seed || 'op' || g) (one in ten on account, a credit) and
	// its receivable. Application g: source a receipt, an opening or an invoice by fives (ten entries a source), target
	// an invoice or an opening by parity (two entries a target). Refund g: of receipt md5(seed || 'r' || g % 10000),
	// one in five made by an order's cancel.
	for _, s := range []string{
		`INSERT INTO orders.invoices (id, tenant_id, order_id, number_kind, number_financial_year, number_seq, number_display, subtotal_paise, tax_paise,
		        grand_total_paise, issued_at, issued_by_membership_id, terms_days, due_on, company_state_code, place_of_supply, round_off_rule, customer_lead_id, buyer_name)
		   SELECT md5($1::text || 'inv' || g)::uuid, md5($1::text || (g % 5))::uuid, md5($1::text || 'ord' || g)::uuid, 'invoice', '2026-27', g + 1,
		          'INV/' || g, 1000, 0, 1000, now() - (g || ' minutes')::interval, gen_random_uuid(), 30, current_date + 30, '29', '29', false, md5($1::text || 'c' || (g % 400))::uuid, 'Buyer'
		   FROM generate_series(0, 29999) g`,
		`INSERT INTO orders.orders (id, tenant_id, approved_quotation_id, customer_lead_id, state, confirmed_items, subtotal_paise, tax_paise,
		        grand_total_paise, number_seq, invoice_id, confirmed_at, packed_at, invoiced_at, created_at, created_by_membership_id,
		        seller_membership_id, company_state_code, place_of_supply, round_off_rule)
		   SELECT md5($1::text || 'ord' || g)::uuid, md5($1::text || (g % 5))::uuid, gen_random_uuid(), md5($1::text || 'c' || (g % 400))::uuid,
		          'invoiced', '[]'::jsonb, 1000, 0, 1000, g + 1, md5($1::text || 'inv' || g)::uuid, now() - interval '3 days',
		          now() - interval '2 days', now() - interval '1 day', now() - interval '4 days', gen_random_uuid(), gen_random_uuid(), '29', '29', false
		   FROM generate_series(0, 29999) g`,
		`INSERT INTO orders.receivables (tenant_id, invoice_id, order_id, customer_lead_id, invoice_number, issued_at, billed_paise, received_paise,
		        credited_paise, outstanding_paise, updated_at, created_by_membership_id, due_on)
		   SELECT md5($1::text || (g % 5))::uuid, md5($1::text || 'inv' || g)::uuid, md5($1::text || 'ord' || g)::uuid,
		          md5($1::text || 'c' || (g % 400))::uuid, 'INV/' || g, now(), 1000, 0, 0, 1000, now(), gen_random_uuid(), current_date + 30
		   FROM generate_series(0, 29999) g`,
		`INSERT INTO orders.opening_receivables (id, tenant_id, customer_lead_id, kind, number, bill_date, due_on, terms_days, open_paise, import_id,
		        created_at, created_by_membership_id)
		   SELECT md5($1::text || 'op' || g)::uuid, md5($1::text || (g % 5))::uuid, md5($1::text || 'c' || (g % 400))::uuid,
		          CASE WHEN g % 10 = 1 THEN 'on_account' ELSE 'bill' END, 'OLD-' || g, current_date - 400 + (g % 90),
		          current_date - 400 + (g % 90) + CASE WHEN g % 10 = 1 THEN 0 ELSE 30 END, CASE WHEN g % 10 = 1 THEN 0 ELSE 30 END,
		          CASE WHEN g % 10 = 1 THEN -300 ELSE 1000 END, gen_random_uuid(), now(), gen_random_uuid()
		   FROM generate_series(0, 29999) g`,
		`INSERT INTO orders.receivables (tenant_id, opening_receivable_id, customer_lead_id, invoice_number, issued_at, billed_paise, received_paise,
		        credited_paise, outstanding_paise, updated_at, created_by_membership_id, due_on)
		   SELECT md5($1::text || (g % 5))::uuid, md5($1::text || 'op' || g)::uuid, md5($1::text || 'c' || (g % 400))::uuid, 'OLD-' || g, now(),
		          CASE WHEN g % 10 = 1 THEN -300 ELSE 1000 END, 0, 0, CASE WHEN g % 10 = 1 THEN -300 ELSE 1000 END, now(), gen_random_uuid(),
		          current_date - 370 + (g % 90)
		   FROM generate_series(0, 29999) g`,
		`INSERT INTO orders.credit_applications (id, tenant_id, party_id, source_kind, source_id, target_kind, target_id, amount_paise, applied_on,
		        created_at, created_by_membership_id)
		   SELECT md5($1::text || 'ca' || g)::uuid, md5($1::text || (g % 5))::uuid, md5($1::text || 'c' || (g % 400))::uuid,
		          (ARRAY['receipt', 'opening', 'invoice'])[1 + (g / 5) % 3],
		          md5($1::text || (ARRAY['r', 'op', 'inv'])[1 + (g / 5) % 3] || (g % 3000))::uuid,
		          (ARRAY['invoice', 'opening'])[1 + g % 2], md5($1::text || (ARRAY['inv', 'op'])[1 + g % 2] || (15000 + g % 15000))::uuid,
		          100, current_date, now() - (g || ' minutes')::interval, gen_random_uuid()
		   FROM generate_series(1, 30000) g`,
		`INSERT INTO orders.credit_applications (id, tenant_id, party_id, source_kind, source_id, target_kind, target_id, amount_paise, reverses_id,
		        reason, applied_on, created_at, operator_person_id)
		   SELECT md5($1::text || 'rev' || a.g)::uuid, a.tenant_id, a.party_id, a.source_kind, a.source_id, a.target_kind, a.target_id, a.amount_paise,
		          a.id, 'undone', current_date, a.created_at + interval '1 second', gen_random_uuid()
		   FROM (SELECT ca.*, g FROM generate_series(10, 30000, 10) g JOIN orders.credit_applications ca ON ca.id = md5($1::text || 'ca' || g)::uuid) a`,
		`INSERT INTO orders.advance_refunds (id, tenant_id, number_seq, customer_lead_id, receipt_id, order_id, amount_paise, method, paid_on, created_at,
		        created_by_membership_id)
		   SELECT md5($1::text || 'ar' || g)::uuid, md5($1::text || (g % 5))::uuid, g, md5($1::text || 'c' || (g % 400))::uuid,
		          md5($1::text || 'r' || (g % 10000))::uuid, CASE WHEN g % 5 = 0 THEN md5($1::text || 'ord' || (g % 6000))::uuid END, 100, 'neft',
		          current_date, now() - (g || ' minutes')::interval, gen_random_uuid()
		   FROM generate_series(1, 30000) g`,
		`INSERT INTO orders.advance_refunds (id, tenant_id, customer_lead_id, receipt_id, order_id, amount_paise, method, paid_on, reverses_id, reason,
		        created_at, operator_person_id)
		   SELECT md5($1::text || 'arr' || a.g)::uuid, a.tenant_id, a.customer_lead_id, a.receipt_id, a.order_id, a.amount_paise, a.method, a.paid_on,
		          a.id, 'undone', a.created_at + interval '1 second', gen_random_uuid()
		   FROM (SELECT f.*, g FROM generate_series(10, 30000, 10) g JOIN orders.advance_refunds f ON f.id = md5($1::text || 'ar' || g)::uuid) a`,
		// the refresh's other laterals: two payments an order, a credit note on every third invoice, a write-off on every
		// fifth, a cheque (one in hand, one deposited, one cleared by turns) allocated to the order of the same number, and a
		// bounced one's charge on one in three orders
		`INSERT INTO orders.payments (id, tenant_id, order_id, kind, method, amount_paise, received_at, recorded_at, recorded_by_membership_id,
		        cheque_id, cheque_presentation, customer_lead_id)
		   SELECT md5($1::text || 'pay' || g)::uuid, md5($1::text || (g % 5))::uuid, md5($1::text || 'ord' || (g % 30000))::uuid, 'full', 'cheque', 100,
		          now() - (g || ' minutes')::interval, now(), gen_random_uuid(), md5($1::text || 'pchq' || g)::uuid, 1,
		          md5($1::text || 'c' || ((g % 30000) % 400))::uuid
		   FROM generate_series(0, 59999) g`,
		`INSERT INTO orders.credit_notes (id, tenant_id, invoice_id, number_kind, number_financial_year, number_seq, number_display, reason, amount_paise, taxable_value_paise, cgst_paise, sgst_paise, igst_paise, round_off_paise, lines,
		        issued_at, issued_by_membership_id)
		   SELECT md5($1::text || 'cn' || g)::uuid, md5($1::text || (g % 5))::uuid, md5($1::text || 'inv' || g)::uuid, 'credit_note', '2026-27', g + 1,
		          'CN/' || g, 'returned', 100, 100, 0, 0, 0, 0, '[{}]'::jsonb, now(), gen_random_uuid()
		   FROM generate_series(0, 29999, 3) g`,
		`INSERT INTO orders.write_offs (id, tenant_id, order_id, invoice_id, number_seq, amount_paise, reason, created_by_membership_id, issued_at)
		   SELECT md5($1::text || 'wo' || g)::uuid, md5($1::text || (g % 5))::uuid, md5($1::text || 'ord' || g)::uuid, md5($1::text || 'inv' || g)::uuid,
		          g + 1, 100, 'small balance written off', gen_random_uuid(), now()
		   FROM generate_series(0, 29999, 5) g`,
		`INSERT INTO orders.cheques (id, tenant_id, customer_lead_id, cheque_number, drawee_bank, drawee_key, drawer_name, amount_paise, cheque_date,
		        received_on, state, deposited_on, cleared_on, created_by_membership_id, recorded_at, updated_at)
		   SELECT md5($1::text || 'chq' || g)::uuid, md5($1::text || (g % 5))::uuid, md5($1::text || 'c' || (g % 400))::uuid, '123456', 'Bank', 'bank' || g,
		          'Drawer', 100, current_date, current_date, (ARRAY['in_hand', 'deposited', 'cleared'])[1 + g % 3],
		          CASE WHEN g % 3 > 0 THEN current_date END, CASE WHEN g % 3 = 2 THEN current_date END, gen_random_uuid(), now(), now()
		   FROM generate_series(0, 29999) g`,
		`INSERT INTO orders.cheque_allocations (tenant_id, cheque_id, order_id, amount_paise, created_by_membership_id)
		   SELECT md5($1::text || (g % 5))::uuid, md5($1::text || 'chq' || g)::uuid, md5($1::text || 'ord' || g)::uuid, 100, gen_random_uuid()
		   FROM generate_series(0, 29999) g`,
		`INSERT INTO orders.cheque_returns (id, tenant_id, cheque_id, presentation, reason, s138_eligible, memo_received_on, customer_charge_paise,
		        charged_order_id, created_by_membership_id, recorded_at)
		   SELECT md5($1::text || 'ret' || g)::uuid, md5($1::text || (g % 5))::uuid, md5($1::text || 'chq' || g)::uuid, 1, 'technical', false,
		          current_date, 100, md5($1::text || 'ord' || g)::uuid, gen_random_uuid(), now()
		   FROM generate_series(0, 29999, 3) g`,
	} {
		_, err = owner.Exec(ctx, s, seed)
		require.NoError(t, err)
	}
	for _, table := range tables {
		_, err = owner.Exec(ctx, `ANALYZE `+table)
		require.NoError(t, err)
	}
	pgtest.SeedTail(t, owner, tail, tables...) // and analysed

	tid := pgtest.Company(seed, 0)
	key := func(tag string, g int) string {
		var id string
		require.NoError(t, owner.QueryRow(ctx, `SELECT md5($1::text || $2::text || $3::int)::uuid::text`, seed, tag, g).Scan(&id))
		return id
	}
	var kinds, docs, invoices []string
	for g := 0; g < 250; g += 5 { // company 0's
		kinds, docs = append(kinds, "invoice", "opening"), append(docs, key("inv", g), key("op", g))
		invoices = append(invoices, key("inv", g))
	}
	plans := func(file, name string, named map[string]any) map[string]string {
		st := pgtest.ShippedStatement(t, file, name)
		return st.PlanBoth(t, ordersPool(t), tid, st.Args(t, nil, named)...)
	}
	appReversal := pgtest.UniqueKeysWith(t, ordersPool(t), "orders.credit_applications", "reverses_id")
	appKey := pgtest.UniqueKeysWith(t, ordersPool(t), "orders.credit_applications", "id")
	refundReversal := pgtest.UniqueKeysWith(t, ordersPool(t), "orders.advance_refunds", "reverses_id")
	refundKey := pgtest.UniqueKeysWith(t, ordersPool(t), "orders.advance_refunds", "id")
	laterals := map[string]string{"idx_orders_credit_apps_target": "target_id", "idx_orders_credit_apps_source": "source_id"}

	// the refreshes: only their laterals are this task's; the gate pins what they read of credit_applications
	for name, named := range map[string]map[string]any{
		"RefreshReceivable":        {"tenant_id": tid, "order_id": key("ord", 5)},
		"RefreshOpeningReceivable": {"tenant_id": tid, "ids": []string{key("op", 5)}},
	} {
		for mode, plan := range plans("sql/receivables.sql", name, named) {
			what := name + " " + mode
			pgtest.ParsePlan(t, plan).Walk(func(n pgtest.PlanNode) {
				if n.Relation != "credit_applications" {
					return
				}
				col, ok := laterals[n.IndexName]
				require.True(t, ok, "%s reads credit_applications by %s %q:\n%s", what, n.NodeType, n.IndexName, plan)
				require.Equal(t, "Index Scan", n.NodeType, "%s:\n%s", what, plan)
				require.Regexp(t, `\btenant_id = .*\b`+col+` = [^A]`, n.IndexCond, "%s walks %s without fixing tenant_id and %s:\n%s", what, n.IndexName, col, plan)
			})
			got := pgtest.IndexNames(plan)
			for idx := range laterals {
				require.Contains(t, got, idx, "%s never reads %s:\n%s", what, idx, plan)
			}
			if name == "RefreshReceivable" { // the opening's row has no payment, credit note, write-off or cheque to read
				for table, want := range map[string]map[string]string{
					"payments":           {"idx_orders_payments_tenant_order_received": "order_id"},
					"credit_notes":       {"idx_orders_credit_notes_tenant_invoice": "invoice_id"},
					"write_offs":         {"idx_orders_write_offs_tenant_order": "order_id"},
					"cheque_allocations": {"idx_orders_cheque_allocations_order": "order_id"},
					"cheques":            {"cheques_pkey": "id"},
					"cheque_returns":     {"idx_orders_cheque_returns_charged_order": "charged_order_id"},
				} {
					requireOnlyThroughIndexes(t, plan, what, table, want)
				}
			}
		}
	}

	// the balances: a key probe of the projection and of the opening per document named
	pkCond := regexp.MustCompile(`\btenant_id = .*\(document_kind\)::text = [^A].*\bdocument_id = [^A]`)
	for mode, plan := range plans("sql/credit_applications.sql", "ListCreditBalances", map[string]any{"tenant_id": tid, "kinds": kinds, "ids": docs}) {
		what := "ListCreditBalances " + mode
		reads := 0
		pgtest.ParsePlan(t, plan).Walk(func(n pgtest.PlanNode) {
			require.NotContains(t, []string{"Seq Scan", "Sort", "Bitmap Heap Scan"}, n.NodeType, "%s: %s of %s:\n%s", what, n.NodeType, n.Relation, plan)
			if n.Relation == "receivables" {
				reads++
				require.Equal(t, "Index Scan", n.NodeType, "%s:\n%s", what, plan)
				require.Equal(t, "receivables_pkey", n.IndexName, "%s:\n%s", what, plan)
				require.Regexp(t, pkCond, n.IndexCond, "%s probes the projection without fixing its key:\n%s", what, plan)
			}
		})
		require.Positive(t, reads, "%s never reads the projection:\n%s", what, plan)
		pgtest.UniqueKeysWith(t, ordersPool(t), "orders.opening_receivables", "id").RequireProbes(t, plan, what)
		// an invoice with no receivable yet: the invoice and its order by their keys, never a scan
		pgtest.UniqueKeysWith(t, ordersPool(t), "orders.invoices", "id").RequireProbes(t, plan, what)
		pgtest.UniqueKeysWith(t, ordersPool(t), "orders.orders", "id").RequireProbes(t, plan, what)
	}
	for mode, plan := range plans("sql/credit_applications.sql", "ListOrdersOfInvoices", map[string]any{"tenant_id": tid, "invoice_ids": invoices}) {
		pgtest.UniqueKeysWith(t, ordersPool(t), "orders.invoices", "id").RequireProbes(t, plan, "ListOrdersOfInvoices "+mode)
	}

	// by key, with the reversal's probe
	for _, tc := range []struct {
		file, name    string
		named         map[string]any
		key, reversal pgtest.UniqueKeys
	}{
		{"sql/credit_applications.sql", "GetCreditApplication", map[string]any{"tenant_id": tid, "id": key("ca", 5)}, appKey, appReversal},
		{"sql/advance_refunds.sql", "GetAdvanceRefund", map[string]any{"tenant_id": tid, "id": key("ar", 5)}, refundKey, refundReversal},
	} {
		for mode, plan := range plans(tc.file, tc.name, tc.named) {
			what := tc.name + " " + mode
			require.NotContains(t, plan, `"Node Type": "Seq Scan"`, what)
			tc.key.RequireKeyReadsToProbe(t, plan, what)
			tc.reversal.RequireKeyReadsToProbe(t, plan, what)
		}
	}

	// the lists, each walking its own index in order, with the reversal's probe per row
	for _, tc := range []struct {
		file, name string
		named      map[string]any
		index, col string
		reversal   pgtest.UniqueKeys
	}{
		{"sql/credit_applications.sql", "ListLiveCreditApplicationsBySource", map[string]any{"tenant_id": tid, "source_id": key("op", 5)},
			"idx_orders_credit_apps_source", "source_id", appReversal},
		{"sql/advance_refunds.sql", "ListAdvanceRefundsByReceipt", map[string]any{"tenant_id": tid, "receipt_id": key("r", 5)},
			"idx_orders_advance_refunds_receipt", "receipt_id", refundReversal},
		{"sql/advance_refunds.sql", "ListAdvanceRefundsByOrder", map[string]any{"tenant_id": tid, "order_id": key("ord", 5)},
			"idx_orders_advance_refunds_order", "order_id", refundReversal},
	} {
		for mode, plan := range plans(tc.file, tc.name, tc.named) {
			what := tc.name + " " + mode
			own := slices.DeleteFunc(pgtest.IndexNames(plan), func(n string) bool { _, isKey := tc.reversal.Indexes[n]; return isKey })
			require.Equal(t, []string{tc.index}, own, "%s reads other indexes:\n%s", what, plan)
			requireOnlyThroughIndexes(t, plan, what, tc.reversal.Table[len("orders."):], map[string]string{tc.index: tc.col, reversalIndex(tc.reversal): "reverses_id"})
			tc.reversal.RequireKeyReadsToProbe(t, plan, what)
		}
	}
}

// reversalIndex is the one unique key of a reverses_id column.
func reversalIndex(k pgtest.UniqueKeys) string {
	for name := range k.Indexes {
		return name
	}
	return ""
}
