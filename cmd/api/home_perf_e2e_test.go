//go:build integration

// arch-test:no-timeout-needed — newE2EFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().
// arch-test:raw-sql-justified — a bulk seed of a realistic company (tens of thousands of rows) is only
// practical as set-based SQL under the company's tenant; the domain factories write one row per call.

// Latency of GET /api/v1/home/summary on a realistic company (web contract A-1, owner's
// requirement: no inefficient code, p95 under 150 ms). The dataset is seeded in bulk with SQL
// under the company's tenant (RLS applies): 20,000 orders over a year of which about 3% are
// open, 19,000 invoices with their payments and the receivables projection (about 15% still
// owed), 5,000 consignment notes (a few dozen open), 2,000 customers, 300 products with 1,500
// batches, 3,000 reminders of the owner (about 150 pending). Every Home kind is read many
// times over real HTTP, real auth and the real routes, sequentially, after a warm-up, by the
// owner (the whole company) and by a rep (the own scope over 80 customers, review RG1-I3).
// The 150 ms target is logged; the test fails only at five times it (review RG1-M10).

package main

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	crmadapters "github.com/leadkart/leadkart-go/internal/crm/adapters"
	dispatchadapters "github.com/leadkart/leadkart-go/internal/dispatch/adapters"
	identityadapters "github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	identityports "github.com/leadkart/leadkart-go/internal/identity/ports"
	inventoryadapters "github.com/leadkart/leadkart-go/internal/inventory/adapters"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
)

// perfBudget is the owner's target for the Home's p95 (logged); perfCeiling, five times it, is
// what fails the test (review RG1-M10: the measured p95 is about 20 ms, so only an order-of-
// magnitude regression crosses it, never a busy shared runner).
const (
	perfBudget  = 150 * time.Millisecond
	perfCeiling = 5 * perfBudget
)

// The Home runs on the real clock here, so the data is seeded relative to now(): the newest
// order was placed a moment ago and the year of orders before it is spaced 21 minutes apart,
// so the current month holds between about 70 (the 1st) and 2,000 (the last day) orders.
func perfNow() time.Time { return time.Now().UTC() }

func seedPerfCompany(t *testing.T, f e2eFixture, tenantID, membershipID string) {
	t.Helper()
	steps := []string{
		`INSERT INTO crm.crm_leads (id, tenant_id, stage, temperature, contact_name, phone_e164, city, district, created_at)
		   SELECT gen_random_uuid(), $1::uuid, 'interested', 'warm', 'Customer ' || g, '+91' || (9000000000 + g)::text, 'Pune', 'Aundh', timestamptz '2025-05-01'
		   FROM generate_series(1, 2000) g`,
		`CREATE TEMP TABLE perf_leads ON COMMIT DROP AS
		   SELECT id, row_number() OVER (ORDER BY id) AS rn FROM crm.crm_leads WHERE tenant_id = $1::uuid`,
		`INSERT INTO inventory.products (id, tenant_id, sku, name, dosage_form, pack_size, hsn_code, gst_rate_bps, reorder_level, created_at, updated_at, created_by_membership_id)
		   SELECT gen_random_uuid(), $1::uuid, 'SKU-' || g, 'Product ' || g, 'Tablet', '10', '3004', 500, CASE WHEN g % 10 = 0 THEN 500 ELSE 0 END, timestamptz '2025-05-01', timestamptz '2025-05-01', gen_random_uuid()
		   FROM generate_series(1, 300) g`,
		`CREATE TEMP TABLE perf_products ON COMMIT DROP AS
		   SELECT id, row_number() OVER (ORDER BY id) AS rn FROM inventory.products WHERE tenant_id = $1::uuid`,
		`INSERT INTO inventory.batches (id, product_id, tenant_id, batch_number, manufacture_date, expiry_date, manufacturer_name,
		                                manufacturing_licence_number, mrp_paise, purchase_price_paise, quantity_on_hand, quantity_quarantined, created_at, updated_at, created_by_membership_id)
		   SELECT gen_random_uuid(), p.id, $1::uuid, 'B' || p.rn || '-' || k, date '2025-01-01',
		          (date_trunc('month', current_date +((p.rn * k * 17) % 900 - 100) * interval '1 day') + interval '1 month - 1 day')::date,
		          'Acme', 'ML-1', 1000, 500, CASE WHEN (p.rn + k) % 4 = 0 THEN 0 ELSE 50 END, CASE WHEN (p.rn + k) % 60 = 0 AND (p.rn + k) % 4 <> 0 THEN 10 ELSE 0 END,
		          timestamptz '2025-05-01', timestamptz '2025-05-01', gen_random_uuid()
		   FROM perf_products p CROSS JOIN generate_series(1, 5) k`,
		`INSERT INTO orders.orders (id, tenant_id, approved_quotation_id, customer_lead_id, state, confirmed_items, subtotal_paise, tax_paise, grand_total_paise, number_seq,
		                                confirmed_at, packed_at, invoiced_at, dispatched_at, delivered_at, completed_at, cancelled_at, cancel_prior_state, cancelled_by_membership_id, cancel_requested_at, created_at, created_by_membership_id, seller_membership_id,
		                                company_state_code, place_of_supply, round_off_rule)
		     SELECT gen_random_uuid(), $1::uuid, gen_random_uuid(), l.id, s.state,
		            (SELECT jsonb_agg(jsonb_build_object('product_id', pr.id, 'sku', 'S', 'description', 'd', 'quantity', 10, 'unit_mrp_paise', 1000, 'unit_sale_paise', 900, 'gst_rate_bps', 500, 'hsn', '3004'))
		               FROM generate_series(1, 5) k JOIN perf_products pr ON pr.rn = 1 + ((g * k) % 300)),
		            (40000 + (g % 20) * 1000), 0, (40000 + (g % 20) * 1000), g,
		            CASE WHEN s.rank >= 3 THEN c.at + interval '1 hour' END, CASE WHEN s.rank >= 4 THEN c.at + interval '2 hours' END,
		            CASE WHEN s.rank >= 5 THEN c.at + interval '3 hours' END, CASE WHEN s.rank >= 6 THEN c.at + interval '1 day' END,
		            CASE WHEN s.rank >= 7 THEN c.at + interval '2 days' END, CASE WHEN s.rank >= 8 THEN c.at + interval '3 days' END,
		            CASE WHEN s.state = 'cancelled' THEN c.at + interval '1 hour' END, CASE WHEN s.state = 'cancelled' THEN 'quotation_approved' END,
		            CASE WHEN s.state = 'cancelled' THEN $2::uuid END, CASE WHEN s.state = 'cancelled' THEN c.at + interval '1 hour' END, c.at, $2::uuid, $2::uuid, '29', '29', false
		     FROM generate_series(1, 20000) g
		     CROSS JOIN LATERAL (SELECT now() - (20000 - g) * interval '21 minutes' AS at) c
		     CROSS JOIN LATERAL (SELECT CASE
		            WHEN g % 1000 < 940 THEN 'complete'  WHEN g % 1000 < 960 THEN 'cancelled' WHEN g % 1000 < 975 THEN 'quotation_approved'
		            WHEN g % 1000 < 980 THEN 'token_paid' WHEN g % 1000 < 985 THEN 'confirmed' WHEN g % 1000 < 990 THEN 'packed'
		            WHEN g % 1000 < 995 THEN 'invoiced' ELSE 'dispatched' END AS state) st
		     CROSS JOIN LATERAL (SELECT st.state, CASE st.state WHEN 'quotation_approved' THEN 1 WHEN 'token_paid' THEN 2 WHEN 'confirmed' THEN 3
		            WHEN 'packed' THEN 4 WHEN 'invoiced' THEN 5 WHEN 'dispatched' THEN 6 WHEN 'complete' THEN 8 ELSE 0 END AS rank) s
		     JOIN perf_leads l ON l.rn = 1 + (g % 2000)`,
		`INSERT INTO orders.invoices (id, tenant_id, order_id, number_kind, number_financial_year, number_seq, number_display, subtotal_paise, tax_paise, grand_total_paise, issued_at, issued_by_membership_id, terms_days, due_on,
		                              company_state_code, place_of_supply, round_off_rule, customer_lead_id, buyer_name)
		   SELECT gen_random_uuid(), $1::uuid, x.id, 'invoice', '2025-26', row_number() OVER (ORDER BY x.created_at), 'INV/' || row_number() OVER (ORDER BY x.created_at),
		          x.grand_total_paise, 0, x.grand_total_paise, x.invoiced_at, $2::uuid, 30, x.invoiced_at::date + 30, '29', '29', false, x.customer_lead_id, 'Perf Buyer'
		   FROM orders.orders x
		   WHERE x.tenant_id = $1::uuid AND x.state IN ('complete', 'invoiced', 'dispatched')`,
		`INSERT INTO orders.sales_ledger (tenant_id, source_id, line_no, kind, seller_membership_id, customer_lead_id, product_id, occurred_at, paise, quantity, created_by_membership_id)
		   SELECT i.tenant_id, i.id, 0, 'invoice', x.seller_membership_id, x.customer_lead_id, pr.id, i.issued_at, x.subtotal_paise, 10, $2::uuid
		   FROM orders.invoices i JOIN orders.orders x ON x.tenant_id = i.tenant_id AND x.id = i.order_id
		   JOIN perf_products pr ON pr.rn = 1 + (x.number_seq % 300)
		   WHERE i.tenant_id = $1::uuid`,
		// a completed order's money came by a cheque that cleared the day it completed (a full payment is a cheque
		// clearance's line since the hand full payment retired, plan 2 Task 13): the cheque, then its line
		`INSERT INTO orders.cheques (id, tenant_id, customer_lead_id, cheque_number, drawee_bank, drawee_key, drawer_name, amount_paise, cheque_date,
		        received_on, state, deposited_on, cleared_on, created_by_membership_id, recorded_at, updated_at)
		   SELECT md5('perfchq' || x.id::text)::uuid, $1::uuid, x.customer_lead_id, lpad((x.number_seq % 1000000)::text, 6, '0'), 'HDFC Bank',
		          'hdfc bank', 'Perf Drawer', x.grand_total_paise, x.completed_at::date, x.completed_at::date, 'cleared', x.completed_at::date,
		          x.completed_at::date, $2::uuid, x.completed_at, x.completed_at
		   FROM orders.orders x WHERE x.tenant_id = $1::uuid AND x.state = 'complete' AND x.completed_at IS NOT NULL
		   AND (extract(epoch FROM x.created_at)::bigint / 1500) % 7 <> 0`,
		`INSERT INTO orders.payments (id, tenant_id, order_id, kind, method, amount_paise, received_at, recorded_at, recorded_by_membership_id,
		        cheque_id, cheque_presentation, customer_lead_id)
		   SELECT gen_random_uuid(), $1::uuid, x.id, 'full', 'cheque', x.grand_total_paise, x.completed_at, x.completed_at, $2::uuid,
		          md5('perfchq' || x.id::text)::uuid, 1, x.customer_lead_id
		   FROM orders.orders x WHERE x.tenant_id = $1::uuid AND x.state = 'complete' AND x.completed_at IS NOT NULL
		   AND (extract(epoch FROM x.created_at)::bigint / 1500) % 7 <> 0`,
		`INSERT INTO orders.receivables (tenant_id, invoice_id, order_id, customer_lead_id, invoice_number, issued_at, billed_paise, received_paise, credited_paise, outstanding_paise, created_by_membership_id, due_on)
		   SELECT i.tenant_id, i.id, i.order_id, o.customer_lead_id, i.number_display, i.issued_at, i.grand_total_paise,
		          COALESCE(p.amount_paise, 0), 0, i.grand_total_paise - COALESCE(p.amount_paise, 0), i.issued_by_membership_id, i.due_on
		   FROM orders.invoices i JOIN orders.orders o ON o.tenant_id = i.tenant_id AND o.id = i.order_id
		   LEFT JOIN orders.payments p ON p.tenant_id = i.tenant_id AND p.order_id = i.order_id
		   WHERE i.tenant_id = $1::uuid`,
		`INSERT INTO dispatch.consignment_notes (id, tenant_id, order_id, customer_lead_id, status, carrier_name, docket_number, box_count, weight_grams, expected_delivery_at, dispatched_at, created_at, created_by_membership_id, packed_at)
		   SELECT gen_random_uuid(), $1::uuid, x.id, x.customer_lead_id,
		          CASE x.state WHEN 'complete' THEN 'delivered' WHEN 'dispatched' THEN 'in_transit' WHEN 'packed' THEN 'pending' ELSE 'delivered' END,
		          'Speedline Cargo', 'CN-' || row_number() OVER (ORDER BY x.created_at), 3, 1000,
		          x.created_at + interval '5 days', CASE WHEN x.state <> 'packed' THEN x.created_at + interval '1 day' END, x.created_at + interval '2 hours', $2::uuid, x.created_at + interval '2 hours'
		   FROM orders.orders x
		   WHERE x.tenant_id = $1::uuid AND x.state IN ('dispatched', 'packed') OR (x.tenant_id = $1::uuid AND x.state = 'complete' AND (extract(epoch FROM x.created_at)::bigint / 1500) % 4 = 0)`,
		`INSERT INTO crm.reminders (id, tenant_id, lead_id, assigned_to_membership_id, created_by_membership_id, type, state, due_at, notes, sent_at, marked_sent_by_membership_id, created_at)
		   SELECT gen_random_uuid(), $1::uuid, l.id, $2::uuid, $2::uuid, 'manual',
		          CASE WHEN g % 20 = 0 THEN 'pending' ELSE 'sent' END,
		          now() + ((g % 40) - 20) * interval '3 hours', 'call',
		          CASE WHEN g % 20 <> 0 THEN timestamptz '2026-04-01' END, CASE WHEN g % 20 <> 0 THEN $2::uuid END, timestamptz '2025-05-01'
		   FROM generate_series(1, 3000) g JOIN perf_leads l ON l.rn = 1 + (g % 2000)`,
	}
	err := pg.NewTransactor(f.Pool).WithinTxPgxTenant(t.Context(), tenantID, func(ctx context.Context, tx pgx.Tx) error {
		for i, sql := range steps {
			args := []any{tenantID}
			if strings.Contains(sql, "$2") {
				args = append(args, membershipID)
			}
			if _, err := tx.Exec(ctx, sql, args...); err != nil {
				t.Fatalf("seed step %d: %v", i+1, err)
			}
		}
		return nil
	})
	require.NoError(t, err)
	analyzeAsOwner(t, f, "orders.orders", "orders.invoices", "orders.cheques", "orders.payments", "orders.receivables", "orders.sales_ledger", "dispatch.consignment_notes",
		"inventory.batches", "inventory.products", "crm.reminders", "crm.crm_leads")
}

// analyzeAsOwner collects planner statistics the way autovacuum does in production. The
// application role does not own the tables, so its own ANALYZE is skipped with a warning and
// the planner would run on default estimates; the container's owner login can do it.
func analyzeAsOwner(t *testing.T, f e2eFixture, tables ...string) {
	t.Helper()
	cfg := f.Pool.Config().ConnConfig.Copy()
	cfg.User, cfg.Password = "leadkart", "leadkart_test"
	conn, err := pgx.ConnectConfig(t.Context(), cfg)
	require.NoError(t, err)
	defer func() { _ = conn.Close(t.Context()) }()
	for _, table := range tables {
		_, err = conn.Exec(t.Context(), "ANALYZE "+table)
		require.NoError(t, err, table)
	}
}

func percentile(sorted []time.Duration, p float64) time.Duration {
	return sorted[min(len(sorted)-1, int(float64(len(sorted))*p))]
}

// logFactTimings times each fact of the Home alone (the median of 15 runs), so a slow Home can
// be traced to the read that makes it slow.
func logFactTimings(t *testing.T, f e2eFixture, tenantID, membershipID string) {
	t.Helper()
	tx := pg.NewTransactor(f.Pool)
	orders, dispatch, inventory := ordersadapters.NewHomeFacts(f.Pool, tx), dispatchadapters.NewHomeFacts(f.Pool, tx), inventoryadapters.NewHomeFacts(f.Pool, tx)
	crm, identity := crmadapters.NewHomeFacts(f.Pool, tx), identityadapters.NewHomeFacts(f.Pool, tx)
	tid := tenancy.ID(tenantID)
	now := perfNow()
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	nextMonth := month.AddDate(0, 1, 0)
	all := homefacts.LeadRestriction{}
	probes := map[string]func() error{
		"orders.StateCounts(month)": func() error { _, err := orders.StateCounts(t.Context(), tid, all, month, nextMonth); return err },
		"orders.Queues(3 states)": func() error {
			_, err := orders.Queues(t.Context(), tid, all, now.AddDate(0, 0, -1), []string{"confirmed", "packed", "invoiced"}, 4)
			return err
		},
		"orders.Receivables(3 rows)": func() error { _, err := orders.Receivables(t.Context(), tid, all, now, 3); return err },
		"orders.CollectedByDay(week)": func() error {
			_, err := orders.CollectedByDay(t.Context(), tid, all, now.AddDate(0, 0, -7), now, commercepolicy.Default().Expiry.BusinessDayUTCOffsetMinutes)
			return err
		},
		"orders.TopProducts(month)": func() error {
			_, err := orders.TopProducts(t.Context(), tid, all, commercepolicy.TargetsBilled, month, nextMonth, 5)
			return err
		},
		"orders.SalesBySeller(month)": func() error {
			_, err := orders.SalesBySeller(t.Context(), tid, all, commercepolicy.TargetsBilled, month, nextMonth, 5)
			return err
		},
		"orders.RecentPayments": func() error {
			_, err := orders.RecentPayments(t.Context(), tid, all, 6, commercepolicy.Default().Expiry.BusinessDayUTCOffsetMinutes)
			return err
		},
		"dispatch.State": func() error {
			_, err := dispatch.State(t.Context(), tid, all, now, now.AddDate(0, 0, -1), 8, 3)
			return err
		},
		"inventory.StockAlerts": func() error { _, err := inventory.StockAlerts(t.Context(), tid, now, 3); return err },
		"crm.Agenda": func() error {
			_, err := crm.Agenda(t.Context(), tid, membershipID, now, now.Add(12*time.Hour), now.AddDate(0, 0, -1), 3)
			return err
		},
		"identity.ActiveMembers": func() error { _, err := identity.ActiveMembers(t.Context(), tid); return err },
	}
	names := make([]string, 0, len(probes))
	for name := range probes {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		var runs []time.Duration
		for range 15 {
			start := time.Now()
			require.NoError(t, probes[name](), name)
			runs = append(runs, time.Since(start))
		}
		slices.Sort(runs)
		t.Logf("FACT %-30s median=%v max=%v", name, runs[len(runs)/2], runs[len(runs)-1])
	}
}

// logNaiveReceivables times what the Home would cost WITHOUT the receivables projection: owed
// per invoice from the invoices, the payments and the credit notes of the whole company, the
// way a read of the source tables must. It is the measurement behind the projection.
func logNaiveReceivables(t *testing.T, f e2eFixture, tenantID string) {
	t.Helper()
	const naive = `SELECT COALESCE(sum(i.grand_total_paise - COALESCE(p.net, 0) - COALESCE(c.total, 0)), 0)
		FROM orders.invoices i
		LEFT JOIN (SELECT order_id, sum(CASE WHEN kind = 'refund' THEN -amount_paise ELSE amount_paise END) AS net
		           FROM orders.payments WHERE tenant_id = $1 GROUP BY order_id) p ON p.order_id = i.order_id
		LEFT JOIN (SELECT invoice_id, sum(amount_paise) AS total FROM orders.credit_notes WHERE tenant_id = $1 GROUP BY invoice_id) c ON c.invoice_id = i.id
		WHERE i.tenant_id = $1 AND i.grand_total_paise - COALESCE(p.net, 0) - COALESCE(c.total, 0) > 0`
	var runs []time.Duration
	for range 9 {
		start := time.Now()
		err := pg.NewTransactor(f.Pool).WithinTxPgxTenant(t.Context(), tenantID, func(ctx context.Context, tx pgx.Tx) error {
			var owed int64
			return tx.QueryRow(ctx, naive, tenantID).Scan(&owed)
		})
		require.NoError(t, err)
		runs = append(runs, time.Since(start))
	}
	slices.Sort(runs)
	t.Logf("NAIVE receivables over the source tables (19,000 invoices, no projection): median=%v max=%v", runs[len(runs)/2], runs[len(runs)-1])
}

func TestE2E_HomeSummary_P95OnARealisticCompany(t *testing.T) {
	f := newE2EFixtureAt(t, perfNow)
	t.Logf("PERF dataset: 20,000 orders over 291 days (about 3%% open), ~19,000 invoices and payments, ~2,700 still owed, ~5,000 consignment notes, 2,000 customers, 300 products, 1,500 batches, 3,000 reminders; the clock is %s", perfNow().Format(time.RFC3339))
	owner := f.registerAndLogin(t, "homeperf")
	seedPerfCompany(t, f, owner.TenantID, owner.MembershipID)
	seedPerfApprovals(t, f, owner.TenantID) // 2,100 waiting permission requests (review FG-I1)
	logNaiveReceivables(t, f, owner.TenantID)
	logFactTimings(t, f, owner.TenantID, owner.MembershipID)

	// A rep (review RG1-I3): the own orders scope over 80 of the 2,000 customers (about 800 orders),
	// with the dispatch permission so the office Home's notes are read inside the scope too.
	rep := f.createMember(t, owner, "perfrep")
	f.assignRole(t, owner.AccessToken, rep.membershipID, f.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	f.grantOverrides(t, owner.AccessToken, rep.membershipID, []string{permission.IdentityPermissions.Dispatch.ConsignmentNotes.Read}, nil)
	require.NoError(t, pg.NewTransactor(f.Pool).WithinTxPgxTenant(t.Context(), owner.TenantID, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE crm.crm_leads SET assignee_membership_id = $2::uuid, assigned_at = now()
			WHERE tenant_id = $1::uuid AND id IN (SELECT id FROM crm.crm_leads WHERE tenant_id = $1::uuid ORDER BY id LIMIT 80)`, owner.TenantID, rep.membershipID)
		return err
	}))
	// A team lead (review FG-M2): their team's orders and notes are read inside the leads of two
	// reports, 380 of the 2,000 customers (the rep above holds 80, the second 300).
	tl := f.createMember(t, owner, "perftl")
	f.assignRole(t, owner.AccessToken, tl.membershipID, f.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.TeamLead))
	f.grantOverrides(t, owner.AccessToken, tl.membershipID, []string{permission.IdentityPermissions.Dispatch.ConsignmentNotes.Read}, nil)
	rep2 := f.createMember(t, owner, "perfrep2")
	f.assignRole(t, owner.AccessToken, rep2.membershipID, f.roleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	for _, report := range []string{rep.membershipID, rep2.membershipID} {
		if r := f.authedJSON(t, http.MethodPut, "/api/v1/users/"+report+"/manager", owner.AccessToken,
			identityports.AssignUserManagerRequest{ManagerID: tl.membershipID}); r.status != http.StatusOK {
			t.Fatalf("report -> team lead: %d %s", r.status, r.body)
		}
	}
	require.NoError(t, pg.NewTransactor(f.Pool).WithinTxPgxTenant(t.Context(), owner.TenantID, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE crm.crm_leads SET assignee_membership_id = $2::uuid, assigned_at = now()
			WHERE tenant_id = $1::uuid AND id IN (SELECT id FROM crm.crm_leads WHERE tenant_id = $1::uuid AND assignee_membership_id IS NULL ORDER BY id LIMIT 300)`, owner.TenantID, rep2.membershipID)
		return err
	}))
	analyzeAsOwner(t, f, "crm.crm_leads")
	repTok := f.loginToken(t, rep.email, rep.password)
	tlTok := f.loginToken(t, tl.email, tl.password)

	for _, c := range []struct{ who, tok, kind string }{
		{"owner", owner.AccessToken, "owner"}, {"owner", owner.AccessToken, "office"}, {"owner", owner.AccessToken, "rep"}, {"owner", owner.AccessToken, "accounts"},
		{"rep", repTok, "rep"}, {"rep", repTok, "office"}, {"tl", tlTok, "office"}, {"tl", tlTok, "rep"},
	} {
		var samples []time.Duration
		var bytes int
		for i := range 220 {
			start := time.Now()
			st, body := f.homeSummary(t, c.tok, c.kind)
			took := time.Since(start)
			require.Equal(t, http.StatusOK, st, string(body))
			if i >= 20 { // warm-up: plans, pool, caches
				samples = append(samples, took)
				bytes = len(body)
			}
			if i == 0 && c.who == "owner" && c.kind == "owner" { // the answer is the real one, not an empty Home
				// 2,100 requests wait: the Home reads one window of 100 and says the count is a floor
				for _, want := range []string{`"approvals":{"count":100,"count_capped":true`, `"top_products"`, `"label":"Product `, `"payments_age"`, `"campus"`, `"orders_month"`} {
					require.Contains(t, string(body), want)
				}
			}
			if i == 0 && c.who == "tl" && c.kind == "office" {
				require.Contains(t, string(body), `"scope":"team"`, "the team lead's Home reads inside the team's leads")
			}
			if i == 0 && c.who == "rep" && c.kind == "rep" {
				require.Contains(t, string(body), `"my_orders":{"items":[{`, "the rep's own orders are found")
				require.Contains(t, string(body), `"scope":"own"`)
			}
		}
		slices.Sort(samples)
		p50, p95, p99 := percentile(samples, 0.50), percentile(samples, 0.95), percentile(samples, 0.99)
		t.Logf("PERF who=%-5s kind=%-8s n=%d bytes=%d p50=%v p95=%v p99=%v max=%v", c.who, c.kind, len(samples), bytes, p50, p95, p99, samples[len(samples)-1])
		// Review RG1-M10: a wall-clock gate on a shared runner is noise. The owner's 150 ms target is
		// logged; the test fails only far past it (perfCeiling), where a missing index or an unbounded
		// read shows up as an order of magnitude, not as a noisy neighbour.
		if p95 >= perfBudget {
			t.Logf("PERF who=%s kind=%s p95 %v is over the %v target (gated at %v)", c.who, c.kind, p95, perfBudget, perfCeiling)
		}
		require.Less(t, p95, perfCeiling, "%s %s Home p95", c.who, c.kind)
	}
}
