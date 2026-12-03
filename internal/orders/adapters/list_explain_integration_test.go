//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; the two companies are seeded by a bounded loop of
// short txs and the 58 others by two bulk statements as the schema owner, all on t.Context().
// arch-test:raw-sql-justified — seeds 34,800 orders and quotations in two statements as the schema owner (FK
// triggers off: the plan, not the quotation graph, is under test) for realistic statistics.

package adapters_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
)

// generatedStatement returns the text of the sqlc constant `name` from a generated file, so the
// plan test judges the statement that ships and not a hand-written copy of it.
func generatedStatement(t *testing.T, file, name string) string {
	t.Helper()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("read %s: %v", file, err)
	}
	src := string(raw)
	_, rest, ok := strings.Cut(src, "const "+name+" = `")
	if !ok {
		t.Fatalf("%s has no const %s", file, name)
	}
	stmt, _, ok := strings.Cut(rest, "`")
	if !ok {
		t.Fatalf("%s: const %s is not closed", file, name)
	}
	return stmt
}

// TestListPages_UseTenantCreatedIndex pins the list statements' plan under RLS:
// the unfiltered newest-first page of a tenant is served by the
// (tenant_id, created_at DESC, id DESC) index with no Sort node and no Seq Scan.
func TestListPages_UseTenantCreatedIndex(t *testing.T) {
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	orders := adapters.NewOrderRepository(pool, tx)
	quotes := adapters.NewQuotationRepository(pool, tx)
	tid := tenant.ID(uuid.NewString())
	other := tenant.ID(uuid.NewString())
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range 300 {
		lead := uuid.NewString()
		seedOrderAt(t, orders, tid, lead, base.Add(time.Duration(i)*time.Hour))
		seedQuotationAt(t, quotes, tid, lead, base.Add(time.Duration(i)*time.Hour))
		seedOrderAt(t, orders, other, lead, base.Add(time.Duration(i)*time.Hour))
		seedQuotationAt(t, quotes, other, lead, base.Add(time.Duration(i)*time.Hour))
	}
	// Realistic statistics: the two companies beside 58 others of 300 orders and 300 quotations each, so
	// one company is a small part of each table, as in production (in a table of two companies a scan
	// and a sort cost about what the ordered walk does), written as the schema owner with the foreign
	// keys off. The statistics are gathered as the owner too: the application role does not own the
	// tables, and PostgreSQL skips its ANALYZE with only a warning, which left the plan to whatever
	// statistics an earlier test had left behind. Every company's rows go back after, the two this test
	// seeded through the repositories included, and so do their pages: the Home's plan gates share the tables.
	owner, err := pgx.Connect(t.Context(), sharedPG.OwnerDSN())
	if err != nil {
		t.Fatalf("connect as owner: %v", err)
	}
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(t.Context())) })
	seeded := pgtest.Rows{
		Where: "tenant_id IN (SELECT md5('lp' || g)::uuid FROM generate_series(0, 57) g) OR tenant_id IN ($1::uuid, $2::uuid)",
		Args:  []any{tid.String(), other.String()},
	}
	ordersRows, quotationRows := seeded, seeded
	ordersRows.Table, quotationRows.Table = "orders.orders", "orders.quotations"
	sharedPG.GiveBack(t, ordersRows, quotationRows)
	for _, stmt := range []string{
		`SET session_replication_role = replica`,
		`INSERT INTO orders.orders (id, tenant_id, approved_quotation_id, customer_lead_id, state, created_at, created_by_membership_id,
			number_seq, seller_membership_id, company_state_code, place_of_supply, round_off_rule)
		 SELECT gen_random_uuid(), md5('lp' || (g % 58))::uuid, gen_random_uuid(), gen_random_uuid(), 'confirmed',
		        timestamptz '2026-01-01 00:00:00Z' + (g || ' minutes')::interval, gen_random_uuid(), g, gen_random_uuid(), '29', '29', false
		 FROM generate_series(1, 17400) g`,
		`INSERT INTO orders.quotations (id, tenant_id, customer_lead_id, state, created_at, created_by_membership_id, number_seq)
		 SELECT gen_random_uuid(), md5('lp' || (g % 58))::uuid, gen_random_uuid(), 'draft',
		        timestamptz '2026-01-01 00:00:00Z' + (g || ' minutes')::interval, gen_random_uuid(), g
		 FROM generate_series(1, 17400) g`,
		`ANALYZE orders.orders`,
		`ANALYZE orders.quotations`,
	} {
		if _, err := owner.Exec(t.Context(), stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	// The statements that ship, as the application runs them: pgx prepares them and, after five
	// executions, may use a GENERIC plan. The plan is therefore the generic plan of the generated
	// statement text itself, taken in a transaction of its own with the tenant set for that transaction
	// only. No planner switch is set: on realistic statistics the planner must choose the ordered walk itself.
	//
	// The list as it opens (no filter) has a statement of its own. Under a generic plan each catch-all
	// `($n IS NULL OR ...)` arm of the filtered statement is estimated at 0.5% of the rows, so its page
	// is estimated at one row, and reading the company's rows through the tenant index and sorting them
	// costs less than the ordered walk (measured: 271 against 326 for orders, 233 against 287 for
	// quotations): plancache would switch every list read to it and sort the company's whole history.
	// The filtered statement only narrows the company's rows: it keeps the tenant index, never a scan.
	cases := []struct{ name, file, unfiltered, filtered, index string }{
		{"orders", "db/orders.sql.go", "listOrdersPageUnfiltered", "listOrdersPage", "idx_orders_orders_tenant_created"},
		{"quotations", "db/quotations.sql.go", "listQuotationsPageUnfiltered", "listQuotationsPage", "idx_orders_quotations_tenant_created"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { // arch-test:serial — shares one seeded tenant
			plan := func(constName string, args ...any) string {
				t.Helper()
				dbtx, err := pool.Begin(t.Context())
				if err != nil {
					t.Fatalf("begin: %v", err)
				}
				defer func() { _ = dbtx.Rollback(context.WithoutCancel(t.Context())) }()
				rlstest.SetSessionTenant(t, t.Context(), dbtx, tid.String())
				got, err := pgtest.Statement{SQL: generatedStatement(t, c.file, constName)}.GenericPlan(t.Context(), dbtx, args...)
				if err != nil {
					t.Fatalf("the generic plan of the shipped %s: %v", constName, err)
				}
				return got
			}
			opening := plan(c.unfiltered, tid.String(), "9999-12-31T23:59:59Z", "ffffffff-ffff-ffff-ffff-ffffffffffff", 51)
			if !strings.Contains(opening, c.index) {
				t.Errorf("the opening page's plan does not use %s:\n%s", c.index, opening)
			}
			if strings.Contains(opening, `"Node Type": "Sort"`) || strings.Contains(opening, `"Node Type": "Seq Scan"`) {
				t.Errorf("the opening page's plan sorts or seq-scans:\n%s", opening)
			}
			filtered := plan(c.filtered, tid.String(), "confirmed", nil, false, []string{}, nil, nil,
				"9999-12-31T23:59:59Z", "ffffffff-ffff-ffff-ffff-ffffffffffff", 51)
			if !strings.Contains(filtered, c.index) || strings.Contains(filtered, `"Node Type": "Seq Scan"`) {
				t.Errorf("the filtered page's plan leaves the company's index %s:\n%s", c.index, filtered)
			}
		})
	}
}
