//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; seeding is a bounded loop of short txs.

package adapters_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
)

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

	cases := []struct{ name, table, index string }{
		{"orders", "orders.orders", "idx_orders_orders_tenant_created"},
		{"quotations", "orders.quotations", "idx_orders_quotations_tenant_created"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { // arch-test:serial — shares one seeded tenant and one pooled connection
			sql := fmt.Sprintf(`EXPLAIN (FORMAT JSON) SELECT id FROM %s
				WHERE tenant_id = $1::uuid AND (created_at, id) < ('9999-12-31T23:59:59Z'::timestamptz, 'ffffffff-ffff-ffff-ffff-ffffffffffff'::uuid)
				ORDER BY created_at DESC, id DESC LIMIT 51`, c.table)
			var raw []byte
			if err := conn.QueryRow(t.Context(), sql, tid.String()).Scan(&raw); err != nil {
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
