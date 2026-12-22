//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; seeding is a bounded loop of short txs.
// arch-test:sql-contract — the Home reads of orders (home_facts.sql), run on real Postgres under RLS.
// arch-test:raw-sql-reason — the plan gate seeds ten thousand orders with their invoices, payments and
// receivables in four statements as the schema owner (the repositories insert one aggregate at a time, which
// cannot make a company of the size the planner needs) and deletes them again in t.Cleanup.

package adapters_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/domain/advancerefund"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order/ordertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
)

// seedPackedOrderAt persists an order that was confirmed and packed at the given instant.
func seedPackedOrderAt(t *testing.T, repo *adapters.OrderRepository, tid tenant.ID, lead string, at time.Time) string {
	t.Helper()
	o := seedOrderAt(t, repo, tid, lead, at)
	actor := membership.ID(uuid.NewString())
	ref := storedToken(t, tid, o.ID())
	require.NoError(t, repo.UpdateByID(tenancy.WithID(t.Context(), tenancy.ID(tid.String())), tid, o.ID(), func(loaded *order.Order) (bool, error) {
		token := func(by membership.ID, at time.Time) error { return loaded.RecordToken(ref, by, at) }
		confirm := func(by membership.ID, at time.Time) error {
			return loaded.Confirm(order.ConfirmInput{Actor: by, Now: at, ReservationRequestID: uuid.NewString()})
		}
		for _, step := range []func(membership.ID, time.Time) error{token, confirm, func(by membership.ID, at time.Time) error { return ordertest.Pack(loaded, by, at) }} {
			if err := step(actor, at); err != nil {
				return false, err
			}
		}
		return true, nil
	}))
	return o.ID().String()
}

func TestHomeFacts_StateCountsQueuesAndRecent_FollowTheLeadRestrictionAndTheTenant(t *testing.T) {
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewOrderRepository(pool, tx)
	facts := adapters.NewHomeFacts(pool, tx)
	tid, other := tenant.ID(uuid.NewString()), tenant.ID(uuid.NewString())
	mine, theirs := uuid.NewString(), uuid.NewString()
	day := func(d, h int) time.Time { return time.Date(2026, 11, d, h, 0, 0, 0, time.UTC) }

	seedOrderAt(t, repo, tid, mine, day(2, 9))
	seedOrderAt(t, repo, tid, theirs, day(3, 9))
	oldPacked := seedPackedOrderAt(t, repo, tid, mine, day(4, 9))
	seedPackedOrderAt(t, repo, tid, mine, day(20, 9))
	seedPackedOrderAt(t, repo, tid, theirs, day(5, 9))
	seedOrderAt(t, repo, tid, mine, day(1, 0).AddDate(0, -1, 0)) // last month: outside the window
	seedPackedOrderAt(t, repo, other, mine, day(4, 9))           // another company

	all := homefacts.LeadRestriction{}
	own := homefacts.LeadRestriction{Restricted: true, LeadIDs: []string{mine}}
	none := homefacts.LeadRestriction{Restricted: true}
	from, to := day(1, 0), day(1, 0).AddDate(0, 1, 0)

	counts := func(r homefacts.LeadRestriction) map[string]int64 {
		got, err := facts.StateCounts(t.Context(), tenancy.ID(tid), r, from, to)
		require.NoError(t, err)
		m := map[string]int64{}
		for _, c := range got {
			m[c.State] = c.Count
		}
		return m
	}
	require.Equal(t, map[string]int64{"quotation_approved": 2, "packed": 3}, counts(all))
	require.Equal(t, map[string]int64{"quotation_approved": 1, "packed": 2}, counts(own))
	require.Empty(t, counts(none), "a restricted scope with no leads reaches nothing")

	cutoff := day(10, 0)
	queues, err := facts.Queues(t.Context(), tenancy.ID(tid), own, cutoff, []string{"packed", "confirmed"}, 1)
	require.NoError(t, err)
	require.Len(t, queues, 1, "a state with no orders is absent")
	q := queues["packed"]
	require.EqualValues(t, 2, q.Total)
	require.EqualValues(t, 1, q.OverCutoff, "one of the two packed orders of mine is older than the cut-off")
	require.Len(t, q.Oldest, 1)
	require.Equal(t, oldPacked, q.Oldest[0].ID, "the oldest waits first")
	require.EqualValues(t, 1, q.Oldest[0].Items)
	require.Regexp(t, `^SO-\d{4,}$`, q.Oldest[0].Number, "the queue names the order by its human number")

	empty, err := facts.Queues(t.Context(), tenancy.ID(tid), none, cutoff, []string{"packed"}, 4)
	require.NoError(t, err)
	require.Empty(t, empty)

	recent, err := facts.Recent(t.Context(), tenancy.ID(tid), own, 2)
	require.NoError(t, err)
	require.Len(t, recent, 2)
	require.True(t, recent[0].At.After(recent[1].At), "newest first")
	require.Equal(t, mine, recent[0].CustomerLeadID)
	require.Regexp(t, `^SO-\d{4,}$`, recent[0].Number, "the recent list names the order by its human number")

	// Review RG1-I3: the whole company's newest, and the restricted read by the scope's own leads.
	everyone, err := facts.Recent(t.Context(), tenancy.ID(tid), all, 10)
	require.NoError(t, err)
	require.Len(t, everyone, 6, "this company's orders only")
	nothing, err := facts.Recent(t.Context(), tenancy.ID(tid), none, 4)
	require.NoError(t, err)
	require.Empty(t, nothing, "a restricted scope with no leads reaches nothing")

	// Review RG1-C2: the orders behind the Dispatch rows are named inside the scope too.
	ids := []string{recent[0].ID, oldPacked}
	for _, o := range everyone {
		if o.CustomerLeadID == theirs {
			ids = append(ids, o.ID)
		}
	}
	named, err := facts.Customers(t.Context(), tenancy.ID(tid), own, ids)
	require.NoError(t, err)
	require.Len(t, named, 2, "an order outside the scope is left out")
	for _, o := range named {
		require.Equal(t, mine, o.CustomerLeadID)
	}
	named, err = facts.Customers(t.Context(), tenancy.ID(tid), all, ids)
	require.NoError(t, err)
	require.Len(t, named, len(ids))
}

// Review RG1-M9: the owner Home's two "sold" numbers are one measure, the value of the lines
// before tax, so the top-products bars and the team numbers of a month add up to the same.
func TestHomeFacts_TopProductsAndSalesBySeller_MeasureTheSameSold(t *testing.T) {
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewOrderRepository(pool, tx)
	facts := adapters.NewHomeFacts(pool, tx)
	tid := tenant.ID(uuid.NewString())
	a := seedOrderAt(t, repo, tid, uuid.NewString(), time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC))
	b := seedOrderAt(t, repo, tid, uuid.NewString(), time.Date(2026, 11, 5, 9, 0, 0, 0, time.UTC))
	require.Greater(t, a.GrandTotalPaise(), a.SubtotalPaise(), "setup: the lines carry GST")
	from, to := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

	// Nothing is billed yet (the default basis counts invoices), and the orders placed are the
	// "booked" measure: the company chooses which one its Home counts.
	pol, err := facts.Policy(t.Context(), tenancy.ID(tid))
	require.NoError(t, err)
	require.Equal(t, commercepolicy.TargetsBilled, pol.Basis, "the default basis, read with the policy")
	billed, err := facts.SalesBySeller(t.Context(), tenancy.ID(tid), homefacts.LeadRestriction{}, pol.Basis, from, to, 10)
	require.NoError(t, err)
	require.Empty(t, billed, "billed basis: no invoice, no sale")
	booked := commercepolicy.Initial()
	booked.Version = 1
	booked.Policy.Targets.Basis = commercepolicy.TargetsBooked
	_, err = adapters.NewPolicyReplicaRepository(pool, tx).StoreIfNewer(t.Context(), tid, booked)
	require.NoError(t, err)
	pol, err = facts.Policy(t.Context(), tenancy.ID(tid))
	require.NoError(t, err)
	require.Equal(t, commercepolicy.TargetsBooked, pol.Basis)

	top, err := facts.TopProducts(t.Context(), tenancy.ID(tid), homefacts.LeadRestriction{}, pol.Basis, from, to, 10)
	require.NoError(t, err)
	sellers, err := facts.SalesBySeller(t.Context(), tenancy.ID(tid), homefacts.LeadRestriction{}, pol.Basis, from, to, 10)
	require.NoError(t, err)
	var byProduct, bySeller int64
	for _, p := range top {
		byProduct += p.SoldPaise
	}
	for _, s := range sellers {
		bySeller += s.SoldPaise
	}
	want := a.SubtotalPaise() + b.SubtotalPaise()
	require.Equal(t, want, byProduct, "top products: the lines' value before tax")
	require.Equal(t, want, bySeller, "sales by seller: the same measure, never the tax-included grand total")
}

// Review RG1-I5: a payment's business day is its instant at the company's offset, whatever the
// database session's TimeZone (a managed Postgres in India often defaults to Asia/Kolkata).
func TestHomeFacts_CollectedByDay_BucketsByTheBusinessDay_WhateverTheSessionTimeZone(t *testing.T) {
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	facts := adapters.NewHomeFacts(pool, tx)
	payments := adapters.NewPaymentRepository(pool, tx)
	tid := tenant.ID(uuid.NewString())
	o := seedOrderAt(t, adapters.NewOrderRepository(pool, tx), tid, uuid.NewString(), time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC))
	// 20:00 UTC on the 23rd is 01:30 on the 24th in the company's day (+05:30); 14:30 UTC on the
	// 23rd is 20:00 there, still the 23rd.
	addPayment(t, payments, tid, o.ID().String(), payment.KindFull, 100, time.Date(2026, 11, 23, 20, 0, 0, 0, time.UTC))
	addPayment(t, payments, tid, o.ID().String(), payment.KindFull, 7, time.Date(2026, 11, 23, 14, 30, 0, 0, time.UTC))
	// a cleared cheque that came back on the 25th takes its money back that day (RCV-M9); a refund is not a collection
	addPayment(t, payments, tid, o.ID().String(), payment.KindFull, 60, time.Date(2026, 11, 25, 6, 0, 0, 0, time.UTC))
	addPayment(t, payments, tid, o.ID().String(), payment.KindChequeReturn, 25, time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC))
	addPayment(t, payments, tid, o.ID().String(), payment.KindRefund, 5, time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC))
	want := []homefacts.DayAmount{{Date: "2026-11-23", Paise: 7}, {Date: "2026-11-24", Paise: 100}, {Date: "2026-11-25", Paise: 35}}
	from, to := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC), time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC)
	for _, zone := range []string{"UTC", "Asia/Kolkata", "America/New_York"} {
		require.NoError(t, tx.WithinTenantTx(t.Context(), tid.String(), func(ctx context.Context) error {
			ambient, ok := pg.TxFromContext(ctx)
			require.True(t, ok)
			_, err := ambient.Exec(ctx, "SET LOCAL TimeZone = '"+zone+"'")
			require.NoError(t, err)
			got, err := facts.CollectedByDay(ctx, tenancy.ID(tid), homefacts.LeadRestriction{}, from, to, 330)
			require.NoError(t, err)
			require.Equal(t, want, got, "session TimeZone %s", zone)
			return nil
		}))
	}
}

func TestHomeFacts_PolicyIsTheStoredOne_OrTheDefault(t *testing.T) {
	pool := ordersPool(t)
	facts := adapters.NewHomeFacts(pool, pg.NewTransactor(pool))
	got, err := facts.Policy(t.Context(), tenancy.ID(uuid.NewString()))
	require.NoError(t, err)
	require.Equal(t, homefacts.BusinessPolicy{OffsetMinutes: 330, CreditTermsDays: 30, Basis: commercepolicy.TargetsBilled}, got,
		"no stored policy: the defaults (India offset, 30-day terms, billed)")
}

// realisticOrders is the size of the company the plan gate reads: 10,000 orders over nine months, 40
// minutes apart (the month the Home reads holds about 1,100), among twenty other companies of 300.
const realisticOrders = 10000

// seedRealisticOrders fills the orders, invoices, payments and receivables of a company the way a
// real one looks (about 6% of the orders open, most invoices paid), beside twenty others, as the
// schema owner, and gathers the planner statistics as the owner does (the application role does not
// own the tables, and PostgreSQL then skips an ANALYZE with only a warning). Planner choices at a
// few hundred rows are noise, so the plan gate seeds a company of the size it speaks about. The rows
// go away with the test, so they never change the statistics another test reads.
func seedRealisticOrders(t *testing.T, tid tenant.ID) {
	t.Helper()
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	// The pages this gate's plans are priced on are the pages its own rows write, so it takes the tables' storage
	// as well as their rows: TRUNCATE, because a give-back's VACUUM FULL cannot reclaim a page while any
	// transaction of any package's database is open (measured 2026-12-22) — the cluster-wide oldest xmin pins
	// the dead rows, they stay visible, and a gate that ran a moment earlier is priced at several times its size
	// (the run this fixes: 4,499 pages priced for a table holding 740's worth of live rows).
	sharedPG.TruncateAll(t)
	// the rows, their pages and their statistics go back: a deleted row's page is still priced by the next plan gate
	seeded := pgtest.Rows{Where: "tenant_id = $1::uuid OR tenant_id IN (SELECT md5('go' || k)::uuid FROM generate_series(1, 20) k)", Args: []any{tid.String()}}
	var giveBack []pgtest.Rows
	for _, table := range []string{"orders.target_plan_lines", "orders.target_plans", "orders.receivables", "orders.sales_ledger", "orders.receipts", "orders.payments", "orders.invoices", "orders.orders"} {
		seeded.Table = table
		giveBack = append(giveBack, seeded)
	}
	// the long tail of small companies beside them: the generic plan prices the company at 1 / n_distinct(tenant_id). A
	// small company has payments as it has orders, so both tables carry the tail: a tail on the orders alone priced the
	// company at a few orders beside thousands of payments, a lopsided estimate no real table has.
	tail := pgtest.Tail{Seed: "ht", From: 1, To: 5000, Each: 1, Like: tid.String()}
	// The sales targets' tables are seeded too (every table a gated statement reads is the gate's own): they were once
	// left out, and the target reads passed only while those tables had never been analysed (the 10-page default made
	// their indexes cheapest); analysed empty, a Seq Scan of no pages won.
	// The receipts are tailed like the payments (plan 2 Task 11: the Home's money arms read both).
	tailed := []string{"orders.orders", "orders.payments", "orders.receipts", "orders.target_plans", "orders.target_plan_lines"}
	for _, table := range tailed {
		giveBack = append(giveBack, tail.Rows(table))
	}
	sharedPG.GiveBack(t, giveBack...)
	for _, stmt := range []string{
		`SET session_replication_role = replica`, // no foreign keys: the rows are the statistics, not the graph
		`INSERT INTO orders.orders (id, tenant_id, approved_quotation_id, customer_lead_id, state, confirmed_items, subtotal_paise, tax_paise, grand_total_paise, number_seq,
		                            confirmed_at, packed_at, invoiced_at, dispatched_at, delivered_at, completed_at, cancelled_at, cancel_prior_state, cancelled_by_membership_id, cancel_requested_at, created_at, created_by_membership_id, seller_membership_id,
		                            company_state_code, place_of_supply, round_off_rule)
		 SELECT gen_random_uuid(), c.id, gen_random_uuid(), md5('gl' || (g % 1000))::uuid, s.state,
		        jsonb_build_array(jsonb_build_object('product_id', md5('gp' || (g % 300)), 'sku', 'S', 'description', 'd', 'quantity', 10, 'unit_mrp_paise', 1000, 'unit_sale_paise', 900, 'gst_rate_bps', 500, 'hsn', '30049099')),
		        (40000 + (g % 20) * 1000), 0, (40000 + (g % 20) * 1000), g,
		        CASE WHEN s.rank >= 3 THEN a.at + interval '1 hour' END, CASE WHEN s.rank >= 4 THEN a.at + interval '2 hours' END,
		        CASE WHEN s.rank >= 5 THEN a.at + interval '3 hours' END, CASE WHEN s.rank >= 6 THEN a.at + interval '1 day' END,
		        CASE WHEN s.rank >= 7 THEN a.at + interval '2 days' END, CASE WHEN s.rank >= 8 THEN a.at + interval '3 days' END,
		        CASE WHEN s.state = 'cancelled' THEN a.at + interval '1 hour' END, CASE WHEN s.state = 'cancelled' THEN 'quotation_approved' END,
		        CASE WHEN s.state = 'cancelled' THEN md5('gm')::uuid END, CASE WHEN s.state = 'cancelled' THEN a.at + interval '1 hour' END, a.at, md5('gm')::uuid, md5('gs' || (g % 30))::uuid,
		        '29', '29', false
		 FROM (SELECT $1::uuid AS id, $2::int AS n UNION ALL SELECT md5('go' || k)::uuid, 300 FROM generate_series(1, 20) k) c
		 CROSS JOIN LATERAL generate_series(1, c.n) g
		 CROSS JOIN LATERAL (SELECT timestamptz '2026-01-01' + g * interval '40 minutes' AS at) a
		 CROSS JOIN LATERAL (SELECT CASE
		        WHEN g % 100 < 82 THEN 'complete'  WHEN g % 100 < 88 THEN 'cancelled' WHEN g % 100 < 91 THEN 'quotation_approved'
		        WHEN g % 100 < 93 THEN 'token_paid' WHEN g % 100 < 95 THEN 'confirmed' WHEN g % 100 < 97 THEN 'packed'
		        WHEN g % 100 < 98 THEN 'invoiced' ELSE 'dispatched' END AS state) st
		 CROSS JOIN LATERAL (SELECT st.state, CASE st.state WHEN 'quotation_approved' THEN 1 WHEN 'token_paid' THEN 2 WHEN 'confirmed' THEN 3
		        WHEN 'packed' THEN 4 WHEN 'invoiced' THEN 5 WHEN 'dispatched' THEN 6 WHEN 'complete' THEN 8 ELSE 0 END AS rank) s`,
		`INSERT INTO orders.invoices (id, tenant_id, order_id, number_kind, number_financial_year, number_seq, number_display, subtotal_paise, tax_paise, grand_total_paise, issued_at, issued_by_membership_id, terms_days, due_on,
		                              company_state_code, place_of_supply, round_off_rule, customer_lead_id, buyer_name)
		 SELECT gen_random_uuid(), o.tenant_id, o.id, 'invoice', '2025-26', o.number_seq, 'INV/' || o.number_seq, o.grand_total_paise, 0, o.grand_total_paise, o.invoiced_at, md5('gm')::uuid, 30, o.invoiced_at::date + 30,
		        '29', '29', false, o.customer_lead_id, 'Buyer'
		 FROM orders.orders o WHERE (o.tenant_id = $1::uuid OR o.tenant_id IN (SELECT md5('go' || k)::uuid FROM generate_series(1, 20) k))
		   AND o.state IN ('complete', 'invoiced', 'dispatched')`,
		`INSERT INTO orders.sales_ledger (tenant_id, source_id, line_no, kind, seller_membership_id, customer_lead_id, product_id, occurred_at, paise, quantity, created_by_membership_id)
		 SELECT i.tenant_id, i.id, 0, 'invoice', o.seller_membership_id, o.customer_lead_id, md5('gp' || (o.number_seq % 300))::uuid, i.issued_at, o.subtotal_paise, 10, md5('gm')::uuid
		 FROM orders.invoices i JOIN orders.orders o ON o.tenant_id = i.tenant_id AND o.id = i.order_id
		 WHERE i.tenant_id = $1::uuid OR i.tenant_id IN (SELECT md5('go' || k)::uuid FROM generate_series(1, 20) k)`,
		`INSERT INTO orders.payments (id, tenant_id, order_id, kind, method, amount_paise, received_at, recorded_at, recorded_by_membership_id,
		        cheque_id, cheque_presentation, customer_lead_id)
		 SELECT gen_random_uuid(), o.tenant_id, o.id, 'full', 'cheque', o.grand_total_paise, o.completed_at, o.completed_at, md5('gm')::uuid,
		        gen_random_uuid(), 1, o.customer_lead_id
		 FROM orders.orders o WHERE (o.tenant_id = $1::uuid OR o.tenant_id IN (SELECT md5('go' || k)::uuid FROM generate_series(1, 20) k))
		   AND o.state = 'complete' AND o.number_seq % 7 <> 0`,
		// plan 2 Task 11: receipts at the volume a company records them (fix round, review M1: a receipt for every seventh
		// order priced the company at about one receipt under a generic plan, where its two receipts indexes tie): every
		// completed order's money also came in as a receipt, on the day it completed (on the company's day), recorded then;
		// one in five of those left some on account
		`INSERT INTO orders.receipts (id, tenant_id, number_seq, customer_lead_id, amount_paise, method, received_on, on_account_paise,
		                              created_at, created_by_membership_id)
		 SELECT gen_random_uuid(), o.tenant_id, o.number_seq, o.customer_lead_id, o.grand_total_paise, 'neft',
		        (o.completed_at AT TIME ZONE 'UTC' + interval '5 hours 30 minutes')::date, CASE WHEN o.number_seq % 5 = 0 THEN 100 ELSE 0 END,
		        o.completed_at, md5('gm')::uuid
		 FROM orders.orders o WHERE (o.tenant_id = $1::uuid OR o.tenant_id IN (SELECT md5('go' || k)::uuid FROM generate_series(1, 20) k))
		   AND o.state = 'complete'`,
		`INSERT INTO orders.receivables (tenant_id, invoice_id, order_id, customer_lead_id, invoice_number, issued_at, billed_paise, received_paise, credited_paise, outstanding_paise, created_by_membership_id, due_on)
		 SELECT i.tenant_id, i.id, i.order_id, o.customer_lead_id, i.number_display, i.issued_at, i.grand_total_paise,
		        COALESCE(p.amount_paise, 0), 0, i.grand_total_paise - COALESCE(p.amount_paise, 0), md5('gm')::uuid, i.due_on
		 FROM orders.invoices i JOIN orders.orders o ON o.tenant_id = i.tenant_id AND o.id = i.order_id
		 LEFT JOIN orders.payments p ON p.tenant_id = i.tenant_id AND p.order_id = i.order_id
		 WHERE i.tenant_id = $1::uuid OR i.tenant_id IN (SELECT md5('go' || k)::uuid FROM generate_series(1, 20) k)`,
		// Task 9 (review I1): the opening receivables of the old books, 5,000 for the company (300 for each
		// other), over its customers: one in ten an opening credit, one in ten paid, due over the four months
		// before the cut-over and the month after
		`INSERT INTO orders.receivables (tenant_id, opening_receivable_id, customer_lead_id, invoice_number, issued_at, billed_paise, received_paise, credited_paise, outstanding_paise, created_by_membership_id, due_on)
		 SELECT c.id, gen_random_uuid(), md5('gl' || (g % 1000))::uuid, 'OLD-' || g, timestamptz '2025-12-01',
		        CASE WHEN g % 10 = 0 THEN -300 ELSE 1000 END, CASE WHEN g % 10 = 5 THEN 1000 ELSE 0 END, 0,
		        CASE WHEN g % 10 = 0 THEN -300 WHEN g % 10 = 5 THEN 0 ELSE 1000 END, md5('gm')::uuid, date '2025-09-01' + (g % 150)
		 FROM (SELECT $1::uuid AS id, 5000 AS n UNION ALL SELECT md5('go' || k)::uuid, 300 FROM generate_series(1, 20) k) c
		 CROSS JOIN LATERAL generate_series(1, c.n) g`,
		// the sales targets of the company's 30 sellers and every other company's, a year of months each: half set
		// as a value, half as product lines (three a plan)
		`INSERT INTO orders.target_plans (tenant_id, id, membership_id, period, value_paise, version, updated_by, updated_at, created_by_membership_id)
		 SELECT c.id, md5(c.id::text || 'tp' || m || '-' || p)::uuid, md5('gs' || m)::uuid,
		        to_char(date '2025-10-01' + p * interval '1 month', 'YYYY-MM'), CASE WHEN m % 2 = 0 THEN 500000 END, 1, md5('gm')::uuid, now(), md5('gm')::uuid
		 FROM (SELECT $1::uuid AS id UNION ALL SELECT md5('go' || k)::uuid FROM generate_series(1, 20) k) c
		 CROSS JOIN generate_series(0, 29) m CROSS JOIN generate_series(0, 11) p`,
		`INSERT INTO orders.target_plan_lines (tenant_id, plan_id, product_id, quantity, created_by_membership_id)
		 SELECT tp.tenant_id, tp.id, md5('gp' || j)::uuid, 10, md5('gm')::uuid
		 FROM orders.target_plans tp CROSS JOIN generate_series(0, 2) j
		 WHERE (tp.tenant_id = $1::uuid OR tp.tenant_id IN (SELECT md5('go' || k)::uuid FROM generate_series(1, 20) k)) AND tp.value_paise IS NULL`,
	} {
		var args []any
		if strings.Contains(stmt, "$1") {
			args = append(args, tid.String())
		}
		if strings.Contains(stmt, "$2") {
			args = append(args, realisticOrders)
		}
		_, err = owner.Exec(ctx, stmt, args...)
		require.NoError(t, err, stmt)
	}
	for _, table := range []string{"orders.orders", "orders.payments", "orders.receipts", "orders.invoices", "orders.receivables", "orders.sales_ledger", "orders.target_plans", "orders.target_plan_lines"} {
		_, err = owner.Exec(ctx, "ANALYZE "+table)
		require.NoError(t, err)
	}
	pgtest.SeedTail(t, owner, tail, tailed...)
}

// The Home statements as the application runs them, under RLS: the month count and the
// invoice queue are served by the tenant/state/created indexes, never a sequential scan.
func TestHomeFacts_Statements_NeverSeqScan(t *testing.T) {
	pool := ordersPool(t)
	tid := tenant.ID(uuid.NewString())
	seedRealisticOrders(t, tid)
	// every read below runs in a transaction of its own, under the company's tenant for that transaction only
	begin := func() pgx.Tx {
		dbtx, err := pool.Begin(t.Context())
		require.NoError(t, err)
		rlstest.SetSessionTenant(t, t.Context(), dbtx, tid.String())
		return dbtx
	}
	reads := begin()

	// The orders run from 2026-01-01 at 40 minutes apart; the Home reads "this month" (September),
	// the last week, the thirty days of credit terms and the invoice ageing from the newest of them.
	newest := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Add(realisticOrders * 40 * time.Minute)
	monthFrom := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	// A rep's scope (review RG1-I3): 40 of the company's 1,000 customer leads, about 400 orders.
	repLeads := make([]string, 0, 40)
	for k := range 40 {
		var id string
		require.NoError(t, reads.QueryRow(t.Context(), `SELECT md5('gl' || $1::int)::uuid::text`, k).Scan(&id))
		repLeads = append(repLeads, id)
	}
	var someOrders []string
	rows, err := reads.Query(t.Context(), `SELECT id::text FROM orders.orders WHERE tenant_id = $1::uuid ORDER BY created_at DESC LIMIT 8`, tid.String())
	require.NoError(t, err)
	someOrders, err = pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	require.NoError(t, reads.Rollback(t.Context()))
	named := func(restricted bool) map[string]any {
		leads := []string{}
		if restricted {
			leads = repLeads
		}
		return map[string]any{
			"tenant_id": tid.String(), "placed_from": monthFrom, "placed_to": monthFrom.AddDate(0, 1, 0), "cutoff": newest.AddDate(0, 0, -1),
			"restrict_leads": restricted, "lead_ids": leads, "row_limit": int32(4), "order_ids": someOrders,
			"states": []string{"confirmed", "packed", "invoiced"}, "per_state": int32(4),
			"today":         time.Date(newest.Year(), newest.Month(), newest.Day(), 0, 0, 0, 0, time.UTC),
			"received_from": newest.AddDate(0, 0, -7), "received_to": newest, "day_zero": newest.AddDate(0, 0, -7),
			// the receipts' window and the recent payments' day grid (plan 2 Task 11)
			"received_on_from": newest.AddDate(0, 0, -7).Format(time.DateOnly), "received_on_to": newest.AddDate(0, 0, 1).Format(time.DateOnly),
			"first_day": "2000-01-01",
			// the sales targets' statements: the same month, a rep's own members, the plans of a few months
			"from_at": monthFrom, "to_at": monthFrom.AddDate(0, 1, 0), "restrict_members": restricted, "member_ids": repLeads,
			"product_ids": repLeads, "period_from": "2026-07", "period_to": "2026-09", "period": "2026-09",
		}
	}
	// Each statement must be served by its own index, exactly, for the whole company AND for a rep's
	// scope (every statement that takes restrict_leads is planned both ways): the month reads by the
	// tenant/created range, the queues by the tenant/state/created one, the newest lists of the whole
	// company by the ordered walk of their index (no Sort node: the first rows are the answer), the
	// lists of a scope by its own leads (a top-N sort over the scope's orders, bounded by the scope),
	// the money reads by the receivables and payments indexes added for them, the order names by the
	// primary key. The company is large enough that the planner has no tie to break: g5b's unique
	// (tenant, number) index, the narrowest index of orders.orders, is never chosen here, so it needs
	// no exception. No `enable_*` switch is set; a sequential scan fails.
	//
	// A scope on the month reads (state counts, top products, sales by seller) and on the queues is
	// one shape per plan: the custom plan folds `NOT restrict_leads OR ...` and reads the scope's
	// leads through the lead index (bounded by the scope; a queue probes them once per asked state);
	// the generic plan keeps the month range or the state. Both are pinned exactly. The orders sit
	// beside a long tail of 5,000 small companies (lane ST): the generic plan prices the company at
	// 1 / n_distinct(tenant_id), so a read the company alone bounds looks as cheap as the month.
	type gate struct {
		indexes    []string
		generic    []string // the generic plan's indexes, when they differ from the custom plan's
		restricted bool     // planned with the rep's scope
		noSort     bool
		// scopeBound: what the custom plan of a scope must also fix in every index condition
		scopeBound string
		// orderedArms: indexes an arm walks in the list's order under its own LIMIT (the scan's parent is the Limit: no
		// Sort of the company's or the customer's rows)
		orderedArms []string
		// genericGroupedArms: indexes a generic plan's arm walks in its GROUP BY's order, the scan feeding the Aggregate
		// directly (no Sort); a custom plan, which sees the window's real size, may read the range as a bitmap and sort it
		genericGroupedArms []string
		// boundedSort: every Sort orders only rows a LIMIT bounded (the merge of the arms), never a table's rows
		boundedSort bool
	}
	month, byLead := []string{"idx_orders_orders_tenant_created"}, []string{"idx_orders_orders_tenant_lead_created"}
	queue := []string{"idx_orders_orders_tenant_pipeline"}
	// What bounds the Home's aggregates and queues where they read these indexes: the month is the
	// range of the tenant/created index, a queue is one state of the tenant/state/created one (the
	// live work, never the history: with the company priced at a few rows beside the long tail of
	// small companies, the generic plans read these indexes by the company alone, the whole history,
	// until the statements were reshaped). Index Cond carries the bound, so the read is that range.
	// Every index a bounded statement may read is listed with its bound: a read of an index without one fails.
	// A scope's month reads go by its leads in the month (the lead index with the month in its condition).
	bounds := map[string]string{
		"idx_orders_orders_tenant_created": "(created_at >= ", "idx_orders_orders_tenant_lead_created": "(created_at >= ",
		"idx_orders_orders_tenant_pipeline": "(state = ",
		// the collections window: the payments' instants, the receipts' dates; a payment's order by its key
		"idx_orders_payments_tenant_received": "(received_at >= ", "idx_orders_receipts_tenant_date": "(received_on >= ", "orders_pkey": "(id = ",
		"idx_orders_receipts_customer_date": "(received_on >= ",
	}
	bounded := map[string]bool{
		"HomeOrderStateCounts": true, "HomeQueues": true, "HomeSalesBySeller": true, "HomeTopProducts": true, "HomeCollectedByDay": true,
	}
	gates := map[string][]gate{
		"HomeOrderStateCounts": {{indexes: month}, {indexes: byLead, generic: month, restricted: true}},
		// a queue is the company's orders in one asked state; a rep's, the scope's orders in that state (the
		// custom plan fixes the leads in the index condition too, scopeBound): the live work, never the history
		"HomeQueues":              {{indexes: queue}, {indexes: queue, restricted: true, scopeBound: "customer_lead_id = "}},
		"HomeRecentOrders":        {{indexes: month, noSort: true}},
		"HomeRecentOrdersOfLeads": {{indexes: byLead, restricted: true}},
		// plan 2 Task 11 (F28): the newest receipts and the newest payments, each arm walking its index in the list's order
		// under its LIMIT, then one sort of at most 2 x row_limit rows; a payment's order is a key probe
		"HomeRecentPayments": {{indexes: []string{"idx_orders_payments_tenant_received", "idx_orders_receipts_tenant_date", "orders_pkey"},
			orderedArms: []string{"idx_orders_payments_tenant_received", "idx_orders_receipts_tenant_date"}, boundedSort: true}},
		// a scope: per lead, its newest payments and its newest receipts, each walked in the list's order under its LIMIT
		// (fix round, review M6: the payments arm read and sorted each lead's whole payment history through its orders),
		// then one sort of what those LIMITs bounded; exactly these indexes, in both plan modes
		"HomeRecentPaymentsOfLeads": {{indexes: []string{"idx_orders_payments_customer_received", "idx_orders_receipts_customer_date"}, restricted: true,
			orderedArms: []string{"idx_orders_payments_customer_received", "idx_orders_receipts_customer_date"}, boundedSort: true}},
		"HomeTopProducts":   {{indexes: month}, {indexes: byLead, generic: month, restricted: true}},
		"HomeSalesBySeller": {{indexes: month}, {indexes: byLead, generic: month, restricted: true}},
		// bill-wise, at the stored outstanding (plan 2 Task 11): the open rows alone
		// (a rep's scope: with the old books' openings in the table, the custom plan reads the scope's 40 customers
		// through the customer index, bounded by the scope, rather than walking the company's open rows)
		"HomeReceivablesTotals": {
			{indexes: []string{"idx_orders_receivables_tenant_open_due"}},
			{indexes: []string{"idx_orders_receivables_customer"}, generic: []string{"idx_orders_receivables_tenant_open_due"}, restricted: true},
		},
		"HomeOverdueReceivables": {
			{indexes: []string{"idx_orders_receivables_tenant_open_due"}, noSort: true},
			{indexes: []string{"idx_orders_receivables_tenant_open_due"}, restricted: true, noSort: true},
		},
		// the payments by their instant and the receipts by their date (plan 2 Task 11), each a short range of its index (a
		// scope also probes each payment's order by its key). The receipts arm sums each day inside the arm (fix round,
		// review M1), so the company's walk of idx_orders_receipts_tenant_date feeds its sorted grouping in index
		// order, with no Sort: under a generic plan, which prices the company at 1 / n_distinct(tenant_id), that order is
		// what keeps it off idx_orders_receipts_customer_date (both tenant-led).
		// Planned both ways, as the reader ships it plain. A generic plan cannot fold the catch-all scope arm, so it
		// keeps the payment's order probe (orders_pkey) as a filter that never runs for the company. A rep's scope under a
		// custom plan reads its 40 customers' receipts through the customer index, the window in the Index Cond.
		"HomeCollectedByDay": {
			{indexes: []string{"idx_orders_payments_tenant_received", "idx_orders_receipts_tenant_date"}, generic: []string{"idx_orders_payments_tenant_received", "idx_orders_receipts_tenant_date", "orders_pkey"},
				genericGroupedArms: []string{"idx_orders_receipts_tenant_date"}},
			{indexes: []string{"idx_orders_payments_tenant_received", "idx_orders_receipts_customer_date", "orders_pkey"}, generic: []string{"idx_orders_payments_tenant_received", "idx_orders_receipts_tenant_date", "orders_pkey"}, restricted: true},
		},
		"HomeOrderCustomers": {{indexes: []string{"orders_pkey"}}, {indexes: []string{"orders_pkey"}, restricted: true}},
	}
	// The ledger and sales-target statements: by the ledger's or the orders' own indexes, never a
	// sequential scan, whether the read is the whole company's or a scope's members.
	for _, file := range []struct{ path, name string }{
		{"sql/home_facts.sql", "HomeSalesBySellerBilled"}, {"sql/home_facts.sql", "HomeTopProductsBilled"},
		{"sql/home_facts.sql", "HomeSalesByDayBilled"}, {"sql/home_facts.sql", "HomeSalesByDayBooked"},
		{"sql/targets.sql", "BilledByMember"}, {"sql/targets.sql", "BookedByMember"}, {"sql/targets.sql", "ListTargetPlans"},
		{"sql/targets.sql", "ListMembersWithTargetSet"},
	} {
		st := pgtest.ShippedStatement(t, file.path, file.name)
		for _, restricted := range []bool{false, true} {
			args := st.Args(t, nil, named(restricted))
			for mode, plan := range map[string]func(pgx.Tx) (string, error){
				"custom":  func(dbtx pgx.Tx) (string, error) { return st.Plan(t.Context(), dbtx, args...) },
				"generic": func(dbtx pgx.Tx) (string, error) { return st.GenericPlan(t.Context(), dbtx, args...) },
			} {
				dbtx := begin()
				got, err := plan(dbtx)
				require.NoError(t, dbtx.Rollback(t.Context()))
				require.NoError(t, err)
				what := fmt.Sprintf("%s (%s, restricted=%v)", file.name, mode, restricted)
				require.False(t, strings.Contains(got, `"Node Type": "Seq Scan"`), "%s seq-scans:\n%s", what, got)
			}
		}
	}
	for name, variants := range gates {
		st := pgtest.ShippedStatement(t, "sql/home_facts.sql", name)
		for _, g := range variants {
			args := st.Args(t, nil, named(g.restricted))
			for mode, plan := range map[string]func(pgx.Tx) (string, error){
				"custom":  func(dbtx pgx.Tx) (string, error) { return st.Plan(t.Context(), dbtx, args...) },
				"generic": func(dbtx pgx.Tx) (string, error) { return st.GenericPlan(t.Context(), dbtx, args...) },
			} {
				dbtx := begin()
				got, err := plan(dbtx)
				require.NoError(t, dbtx.Rollback(t.Context()))
				require.NoError(t, err)
				what := fmt.Sprintf("%s (%s, restricted=%v)", name, mode, g.restricted)
				want := g.indexes
				if mode == "generic" && g.generic != nil {
					want = g.generic
				}
				require.Equal(t, slices.Sorted(slices.Values(want)), pgtest.IndexNames(got), "%s reads other indexes than its own:\n%s", what, got)
				if bounded[name] {
					pgtest.ParsePlan(t, got).Walk(func(n pgtest.PlanNode) {
						if n.IndexName == "" {
							return
						}
						bound, ok := bounds[n.IndexName]
						require.True(t, ok, "%s reads %s, which has no bound:\n%s", what, n.IndexName, got)
						require.Contains(t, n.IndexCond, bound, "%s reads %s past its bound:\n%s", what, n.IndexName, got)
						if g.scopeBound != "" && mode == "custom" {
							require.Contains(t, n.IndexCond, g.scopeBound, "%s reads %s past the scope:\n%s", what, n.IndexName, got)
						}
					})
				}
				if g.noSort {
					require.NotContains(t, got, `"Node Type": "Sort"`, "%s sorts instead of walking its index in order:\n%s", what, got)
				}
				requireArmsWalkInOrder(t, got, what, g.orderedArms...)
				if mode == "generic" {
					requireScansFeed(t, got, what, "Aggregate", g.genericGroupedArms...)
				}
				if g.boundedSort {
					requireSortsOnlyBoundedRows(t, got, what)
				}
				require.False(t, strings.Contains(got, `"Node Type": "Seq Scan"`), "%s seq-scans:\n%s", what, got)
			}
		}
	}
}

// F21 (Task 10): a transfer out (a cancelled order's money moved onto the customer's account) is not a collection: the
// money came in once, as the payment it moves. On a day with a payment of 500 and a transfer out of it, Home's collected
// that day is 500 (the transfer neither adds nor takes away), and the recent payments list the payment only, for the
// company and for a restricted scope.
func TestHomeCollectedByDay_SkipsATransfer(t *testing.T) {
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	facts := adapters.NewHomeFacts(pool, tx)
	payments := adapters.NewPaymentRepository(pool, tx)
	tid := tenant.ID(uuid.NewString())
	lead := uuid.NewString()
	o := seedOrderAt(t, adapters.NewOrderRepository(pool, tx), tid, lead, time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC))
	at := time.Date(2026, 11, 23, 6, 0, 0, 0, time.UTC)
	addPayment(t, payments, tid, o.ID().String(), payment.KindFull, 500, at)
	out, err := payment.NewTransferOut(payment.NewInput{ID: payment.ID(uuid.NewString()), TenantID: tid, OrderID: o.ID(), AmountPaise: 500,
		ReceivedAt: at.Add(time.Hour), RecordedAt: at.Add(time.Hour), RecordedByMembership: membership.ID(uuid.NewString())})
	require.NoError(t, err)
	require.NoError(t, underOrderMoneyLock(t, tx, tid, o.ID().String(), func(ctx context.Context) error { return payments.Add(ctx, out) }))

	from, to := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC), time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC)
	for name, r := range map[string]homefacts.LeadRestriction{"the company": {}, "a restricted scope": {Restricted: true, LeadIDs: []string{lead}}} {
		require.NoError(t, tx.WithinTenantTx(t.Context(), tid.String(), func(ctx context.Context) error {
			got, err := facts.CollectedByDay(ctx, tenancy.ID(tid), r, from, to, 330)
			require.NoError(t, err)
			require.Equal(t, []homefacts.DayAmount{{Date: "2026-11-23", Paise: 500}}, got, name)
			recent, err := facts.RecentPayments(ctx, tenancy.ID(tid), r, 10, 330)
			require.NoError(t, err)
			require.Len(t, recent, 1, name)
			require.EqualValues(t, 500, recent[0].AmountPaise, name)
			return nil
		}))
	}
}

// Home's collections count the money received (plan 2 Task 11): receipts by the day received (received_on, on the
// business-day grid) and payments by their instant, as before: on 2026-11-23 a receipt of 5,000, a payment of 3,000 and
// a cheque of 1,000 that came back make 7,000. A cancelled receipt is no money; an advance refund (700 of the receipt)
// is not a collection either way; an order transfer (a transfer_out payment and its order_transfer receipt, 3,000)
// moves money already counted and counts neither way. A receipt of another customer, a day earlier, is the company's
// and outside the scope.
func TestHomeCollectedByDay_CountsReceipts(t *testing.T) {
	b := newMoneyBooks(t)
	lead, other := uuid.NewString(), uuid.NewString()
	day := time.Date(2026, 11, 23, 0, 0, 0, 0, time.UTC)
	start := expiry.DayStart(day, 330)
	payments := adapters.NewPaymentRepository(b.pool, b.tx)
	o, moved := b.newOrder(lead), b.newOrder(lead)

	kept := b.newReceipt(lead, func(in *receipt.NewInput) { in.AmountPaise, in.ReceivedOn = 5_000, day })
	b.addReceipt(kept)
	addPayment(t, payments, b.tid, o.ID().String(), payment.KindFull, 3_000, start.Add(6*time.Hour))
	addPayment(t, payments, b.tid, o.ID().String(), payment.KindChequeReturn, 1_000, start.Add(7*time.Hour))
	gone := b.newReceipt(lead, func(in *receipt.NewInput) { in.AmountPaise, in.ReceivedOn = 2_000, day })
	b.addReceipt(gone)
	b.updateReceipt(gone, func(r *receipt.Receipt) error {
		return r.Cancel("entered twice", creditapplication.Author{MembershipID: b.actor}, b.actor, receipt.ForOrder{}, nowUTC())
	})
	b.updateReceipt(kept, func(r *receipt.Receipt) error { return r.Refund(700, nowUTC()) })
	refund, err := advancerefund.New(advancerefund.NewInput{ID: advancerefund.ID(uuid.NewString()), TenantID: b.tid, NumberSeq: nextDocSeq(),
		CustomerLeadID: lead, ReceiptID: kept.ID(), AmountPaise: 700, Method: payment.MethodNEFT, PaidOn: day,
		Author: creditapplication.Author{MembershipID: b.actor}, Now: nowUTC()})
	require.NoError(t, err)
	require.NoError(t, b.underMoneyLock(lead, func(ctx context.Context) error {
		return adapters.NewAdvanceRefundRepository(b.pool, b.tx).Add(ctx, refund)
	}))
	out, err := payment.NewTransferOut(payment.NewInput{ID: payment.ID(uuid.NewString()), TenantID: b.tid, OrderID: moved.ID(), AmountPaise: 3_000,
		ReceivedAt: start.Add(8 * time.Hour), RecordedAt: start.Add(8 * time.Hour), RecordedByMembership: b.actor})
	require.NoError(t, err)
	require.NoError(t, b.underMoneyLock(lead, func(ctx context.Context) error { return payments.Add(ctx, out) }))
	transfer, err := receipt.NewTransfer(receipt.TransferInput{ID: receipt.ID(uuid.NewString()), TenantID: b.tid, NumberSeq: nextDocSeq(),
		CustomerLeadID: lead, FromOrderID: moved.ID().String(), OrderNumber: "SO-0001", AmountPaise: 3_000, ReceivedOn: day, By: b.actor, Now: nowUTC()})
	require.NoError(t, err)
	b.addReceipt(transfer)
	b.addReceipt(b.newReceipt(other, func(in *receipt.NewInput) { in.AmountPaise, in.ReceivedOn = 900, day.AddDate(0, 0, -1) }))

	facts := adapters.NewHomeFacts(b.pool, b.tx)
	from, to := expiry.DayStart(day.AddDate(0, 0, -3), 330), expiry.DayStart(day.AddDate(0, 0, 3), 330)
	for name, c := range map[string]struct {
		r    homefacts.LeadRestriction
		want []homefacts.DayAmount
	}{
		"the company":        {homefacts.LeadRestriction{}, []homefacts.DayAmount{{Date: "2026-11-22", Paise: 900}, {Date: "2026-11-23", Paise: 7_000}}},
		"a restricted scope": {homefacts.LeadRestriction{Restricted: true, LeadIDs: []string{lead}}, []homefacts.DayAmount{{Date: "2026-11-23", Paise: 7_000}}},
	} {
		got, err := facts.CollectedByDay(b.ctx, tenancy.ID(b.tid.String()), c.r, from, to, 330)
		require.NoError(t, err)
		require.Equal(t, c.want, got, name)
	}
}

// Home's recent payments are the newest money received across receipts and payments, in one order (plan 2 Task 11,
// F28): the business day (a receipt's received_on, a payment's received_at on the company's day), then the instant (a
// receipt's created_at, a payment's received_at), then the id. A receipt recorded after its day shows the last second of
// that day, so the list reads newest first. An order transfer (its receipt and its transfer_out) and a cancelled receipt
// are not listed. The company and a restricted scope answer the same rows.
func TestHomeRecentPayments_OneOrderAcrossReceiptsAndCheques(t *testing.T) {
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	d1, d2, d3 := time.Date(2026, 11, 21, 0, 0, 0, 0, time.UTC), time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC), time.Date(2026, 11, 23, 0, 0, 0, 0, time.UTC)
	at := func(day time.Time, h time.Duration) time.Time { return expiry.DayStart(day, 330).Add(h) }
	payments := adapters.NewPaymentRepository(b.pool, b.tx)
	o, moved := b.newOrder(lead), b.newOrder(lead)
	receiptOn := func(amount int64, day, created time.Time) *receipt.Receipt {
		r := b.newReceipt(lead, func(in *receipt.NewInput) { in.AmountPaise, in.ReceivedOn, in.Now = amount, day, created })
		b.addReceipt(r)
		return r
	}

	addPayment(t, payments, b.tid, o.ID().String(), payment.KindFull, 100, at(d1, 10*time.Hour))
	late := receiptOn(200, d2, at(d3, 2*time.Hour)) // received on the 22nd, recorded on the 23rd
	addPayment(t, payments, b.tid, o.ID().String(), payment.KindFull, 300, at(d2, 20*time.Hour))
	newest := receiptOn(400, d3, at(d3, time.Hour))
	gone := receiptOn(600, d3, at(d3, 4*time.Hour))
	b.updateReceipt(gone, func(r *receipt.Receipt) error {
		return r.Cancel("entered twice", creditapplication.Author{MembershipID: b.actor}, b.actor, receipt.ForOrder{}, nowUTC())
	})
	out, err := payment.NewTransferOut(payment.NewInput{ID: payment.ID(uuid.NewString()), TenantID: b.tid, OrderID: moved.ID(), AmountPaise: 500,
		ReceivedAt: at(d3, 3*time.Hour), RecordedAt: at(d3, 3*time.Hour), RecordedByMembership: b.actor})
	require.NoError(t, err)
	require.NoError(t, b.underMoneyLock(lead, func(ctx context.Context) error { return payments.Add(ctx, out) }))
	transfer, err := receipt.NewTransfer(receipt.TransferInput{ID: receipt.ID(uuid.NewString()), TenantID: b.tid, NumberSeq: nextDocSeq(),
		CustomerLeadID: lead, FromOrderID: moved.ID().String(), OrderNumber: "SO-0001", AmountPaise: 500, ReceivedOn: d3, By: b.actor, Now: at(d3, 3*time.Hour)})
	require.NoError(t, err)
	b.addReceipt(transfer)

	facts := adapters.NewHomeFacts(b.pool, b.tx)
	for name, r := range map[string]homefacts.LeadRestriction{"the company": {}, "a restricted scope": {Restricted: true, LeadIDs: []string{lead}}} {
		got, err := facts.RecentPayments(b.ctx, tenancy.ID(b.tid.String()), r, 10, 330)
		require.NoError(t, err)
		type row struct {
			id     string
			amount int64
			at     time.Time
		}
		rows := make([]row, 0, len(got))
		for _, p := range got {
			require.Equal(t, lead, p.CustomerLeadID, name)
			rows = append(rows, row{p.ID, p.AmountPaise, p.At.UTC()})
		}
		require.Len(t, rows, 4, name)
		require.Equal(t, row{newest.ID().String(), 400, at(d3, time.Hour)}, rows[0], name)
		require.Equal(t, row{late.ID().String(), 200, at(d3, -time.Second)}, rows[1], "%s: recorded a day late, it shows the end of its day", name)
		require.Equal(t, []int64{300, 100}, []int64{rows[2].amount, rows[3].amount}, name)
		require.Equal(t, []time.Time{at(d2, 20*time.Hour), at(d1, 10*time.Hour)}, []time.Time{rows[2].at, rows[3].at}, name)
		for i := 1; i < len(rows); i++ {
			require.False(t, rows[i].at.After(rows[i-1].at), "%s: newest first", name)
		}
	}
	// the list is cut at the limit after the merge: the newest two across both arms
	two, err := facts.RecentPayments(b.ctx, tenancy.ID(b.tid.String()), homefacts.LeadRestriction{}, 2, 330)
	require.NoError(t, err)
	require.Len(t, two, 2)
	require.Equal(t, []string{newest.ID().String(), late.ID().String()}, []string{two[0].ID, two[1].ID})
}

// requireArmsWalkInOrder requires each index to be read by a scan directly under a Limit: the arm walks the index in
// the order it answers in and stops at its LIMIT, with no Sort of the rows it passes.
func requireArmsWalkInOrder(t *testing.T, plan, what string, indexes ...string) {
	t.Helper()
	requireScansFeed(t, plan, what, "Limit", indexes...)
}

// requireScansFeed requires each index to be read by a scan whose parent is a parent node: a Limit for an ordered walk
// that stops at its LIMIT, an Aggregate for a walk whose order feeds a sorted grouping; never a Sort of what it reads.
func requireScansFeed(t *testing.T, plan, what, parentType string, indexes ...string) {
	t.Helper()
	for _, index := range indexes {
		found := false
		var visit func(n, parent pgtest.PlanNode)
		visit = func(n, parent pgtest.PlanNode) {
			if n.IndexName == index {
				found = true
				require.Equal(t, parentType, parent.NodeType, "%s reads %s under a %s, not as an ordered walk under its %s:\n%s", what, index, parent.NodeType, parentType, plan)
			}
			for _, c := range n.Plans {
				visit(c, n)
			}
		}
		visit(pgtest.ParsePlan(t, plan), pgtest.PlanNode{})
		require.True(t, found, "%s does not read %s:\n%s", what, index, plan)
	}
}

// requireSortsOnlyBoundedRows requires every Sort to order rows a LIMIT bounded: beneath it, each table read is under a
// Limit, or is a key probe on the inner side of a nested loop whose outer side is so bounded.
func requireSortsOnlyBoundedRows(t *testing.T, plan, what string) {
	t.Helper()
	var bounded func(n pgtest.PlanNode) bool
	bounded = func(n pgtest.PlanNode) bool {
		switch {
		case n.NodeType == "Limit":
			return true
		case n.NodeType == "Nested Loop" && len(n.Plans) == 2:
			inner := n.Plans[1]
			probe := strings.HasPrefix(inner.NodeType, "Index") && inner.IndexCond != ""
			return bounded(n.Plans[0]) && (probe || bounded(inner))
		case n.Relation != "":
			return false
		}
		for _, c := range n.Plans {
			if !bounded(c) {
				return false
			}
		}
		return true
	}
	pgtest.ParsePlan(t, plan).Walk(func(n pgtest.PlanNode) {
		if strings.Contains(n.NodeType, "Sort") {
			for _, c := range n.Plans {
				require.True(t, bounded(c), "%s sorts rows no LIMIT bounds:\n%s", what, plan)
			}
		}
	})
}

// Receipts of one day, recorded at the same instant, are told apart by id (`received_on DESC, id DESC`): with UUIDv7 ids
// minted in order (what the wires mint), the last recorded comes first, in the company's list and a restricted scope's.
func TestHomeRecentPayments_ReceiptsOfOneDayComeNewestMintedFirst(t *testing.T) {
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	day := time.Date(2026, 11, 21, 0, 0, 0, 0, time.UTC)
	created := expiry.DayStart(day, 330).Add(10 * time.Hour)
	var minted []string
	for i := range 4 {
		r := b.newReceipt(lead, func(in *receipt.NewInput) {
			in.ID, in.AmountPaise, in.ReceivedOn, in.Now = receipt.ID(ids.NewV7().String()), int64(100*(i+1)), day, created
		})
		b.addReceipt(r)
		minted = append(minted, r.ID().String())
	}
	want := []string{minted[3], minted[2], minted[1], minted[0]}

	facts := adapters.NewHomeFacts(b.pool, b.tx)
	for name, r := range map[string]homefacts.LeadRestriction{"the company": {}, "a restricted scope": {Restricted: true, LeadIDs: []string{lead}}} {
		got, err := facts.RecentPayments(b.ctx, tenancy.ID(b.tid.String()), r, 10, 330)
		require.NoError(t, err)
		order := make([]string, 0, len(got))
		for _, p := range got {
			order = append(order, p.ID)
		}
		require.Equal(t, want, order, name)
	}
}
