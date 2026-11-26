//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; seeding is a bounded loop of short txs.

package adapters_test

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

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
	conn, err := pool.Acquire(t.Context())
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer conn.Release()
	rlstest.SetSessionTenantPersistent(t, t.Context(), conn.Conn(), tid.String())
	if _, err := conn.Exec(t.Context(), "ANALYZE orders.orders"); err != nil {
		t.Fatalf("analyze: %v", err)
	}
	if _, err := conn.Exec(t.Context(), "ANALYZE orders.quotations"); err != nil {
		t.Fatalf("analyze: %v", err)
	}

	// At a few hundred rows the planner may price a bitmap scan + a small sort below an ordered
	// index walk; production tables are far larger. Turning the bitmap scan off asks the real
	// question: can the ordered walk serve the page at all.
	if _, err := conn.Exec(t.Context(), "SET enable_bitmapscan = off"); err != nil {
		t.Fatalf("set: %v", err)
	}

	// The statements that ship, as the application runs them: pgx prepares them and, after five
	// executions, uses a GENERIC plan, where the `($n = '' OR ...)` filters cannot fold away. The
	// plan is therefore taken from the generated statement text itself, prepared and executed under
	// plan_cache_mode = force_generic_plan, with every filter at its neutral value.
	if _, err := conn.Exec(t.Context(), "SET plan_cache_mode = force_generic_plan"); err != nil {
		t.Fatalf("set plan_cache_mode: %v", err)
	}
	cases := []struct{ name, file, constName, index string }{
		{"orders", "db/orders.sql.go", "listOrdersPage", "idx_orders_orders_tenant_created"},
		{"quotations", "db/quotations.sql.go", "listQuotationsPage", "idx_orders_quotations_tenant_created"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { // arch-test:serial — shares one seeded tenant and one pooled connection
			stmt := generatedStatement(t, c.file, c.constName)
			if _, err := conn.Exec(t.Context(), "PREPARE list_page AS "+stmt); err != nil {
				t.Fatalf("prepare the shipped %s: %v", c.constName, err)
			}
			defer func() { _, _ = conn.Exec(t.Context(), "DEALLOCATE list_page") }()
			var raw []byte
			// tid is a uuid this test just generated; EXPLAIN EXECUTE cannot take bind parameters
			explain := fmt.Sprintf(`EXPLAIN (FORMAT JSON) EXECUTE list_page('%s'::uuid, '', NULL::uuid, false, '{}'::uuid[], NULL::timestamptz, NULL::timestamptz,
				'9999-12-31T23:59:59Z'::timestamptz, 'ffffffff-ffff-ffff-ffff-ffffffffffff'::uuid, 51)`, tid.String())
			if err := conn.QueryRow(t.Context(), explain).Scan(&raw); err != nil {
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
