//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; seeding is a bounded loop of short txs.

package adapters_test

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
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
	// keys off and given back after. The statistics are gathered as the owner too: the application role
	// does not own the tables, and PostgreSQL skips its ANALYZE with only a warning, which left the
	// plan to whatever statistics an earlier test had left behind.
	owner, err := pgx.Connect(t.Context(), sharedPG.OwnerDSN())
	if err != nil {
		t.Fatalf("connect as owner: %v", err)
	}
	t.Cleanup(func() {
		done := context.WithoutCancel(t.Context())
		for _, table := range []string{"orders.orders", "orders.quotations"} {
			_, _ = owner.Exec(done, `DELETE FROM `+table+` WHERE tenant_id IN (SELECT md5('lp' || g)::uuid FROM generate_series(0, 57) g)`)
			_, _ = owner.Exec(done, `VACUUM FULL ANALYZE `+table) // give the seeded pages back: the Home's plan gates share the table
		}
		_ = owner.Close(done)
	})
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
	// Each plan is taken in a transaction of its own, with the tenant and the planner switches set for
	// that transaction only (SET LOCAL): a session-level SET stays on the pooled connection after it is
	// released, and a later test that is handed it plans without bitmap scans and with forced generic plans.
	//
	// At a few hundred rows the planner may price a bitmap scan + a small sort below an ordered
	// index walk; production tables are far larger. Turning the bitmap scan off asks the real
	// question: can the ordered walk serve the page at all.
	//
	// The statements that ship, as the application runs them: pgx prepares them and, after five
	// executions, uses a GENERIC plan, where the `($n = '' OR ...)` filters cannot fold away. The
	// plan is therefore taken from the generated statement text itself, prepared and executed under
	// plan_cache_mode = force_generic_plan, with every filter at its neutral value.
	cases := []struct{ name, file, constName, index string }{
		{"orders", "db/orders.sql.go", "listOrdersPage", "idx_orders_orders_tenant_created"},
		{"quotations", "db/quotations.sql.go", "listQuotationsPage", "idx_orders_quotations_tenant_created"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { // arch-test:serial — shares one seeded tenant
			dbtx, err := pool.Begin(t.Context())
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer func() { _ = dbtx.Rollback(context.WithoutCancel(t.Context())) }()
			rlstest.SetSessionTenant(t, t.Context(), dbtx, tid.String())
			for _, set := range []string{"SET LOCAL enable_bitmapscan = off", "SET LOCAL plan_cache_mode = force_generic_plan"} {
				if _, err := dbtx.Exec(t.Context(), set); err != nil {
					t.Fatalf("%s: %v", set, err)
				}
			}
			stmt := generatedStatement(t, c.file, c.constName)
			if _, err := dbtx.Exec(t.Context(), "PREPARE list_page AS "+stmt); err != nil {
				t.Fatalf("prepare the shipped %s: %v", c.constName, err)
			}
			// a prepared statement outlives the transaction on the pooled connection
			defer func() { _, _ = dbtx.Exec(t.Context(), "DEALLOCATE list_page") }()
			var raw []byte
			// tid is a uuid this test just generated; EXPLAIN EXECUTE cannot take bind parameters
			explain := fmt.Sprintf(`EXPLAIN (FORMAT JSON) EXECUTE list_page('%s'::uuid, '', NULL::uuid, false, '{}'::uuid[], NULL::timestamptz, NULL::timestamptz,
				'9999-12-31T23:59:59Z'::timestamptz, 'ffffffff-ffff-ffff-ffff-ffffffffffff'::uuid, 51)`, tid.String())
			if err := dbtx.QueryRow(t.Context(), explain).Scan(&raw); err != nil {
				t.Fatalf("explain: %v", err)
			}
			plan := string(raw)
			if !strings.Contains(plan, c.index) {
				t.Errorf("plan does not use %s:\n%s", c.index, plan)
			}
			if strings.Contains(plan, `"Node Type": "Sort"`) || strings.Contains(plan, `"Node Type": "Seq Scan"`) {
				t.Errorf("plan sorts or seq-scans:\n%s", plan)
			}
		})
	}
}
