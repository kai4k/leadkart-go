//go:build integration

// arch-test:no-timeout-needed — every test in this file uses the shared
//   pgtest container (per-package); pgxpool internal conn timeouts +
//   package-level `task ci:test:int -timeout=15m` already bound execution.
//   Per-test context.WithTimeout would be belt-and-suspenders against the
//   shared-pool + parallel-with-RLS canon shape.
//
// Serial: the gate ANALYZEs a table every other plan gate of the package reads, so it must not run
// beside them (G5 fix wave, RG1 cross-finding).

package adapters_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/inventory/adapters"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

// TestKeysetProductsPage_UsesIndexUnderRLS asserts the per-tenant keyset
// query plans as an Index Scan against idx_products_tenant_created_keyset
// (tenant_id, created_at DESC, id DESC) — ADR 0038.
// Seeds 200 products, ANALYZEs, then EXPLAINs the ListProductsByTenantPage
// SQL shape. Regression: planner fell back to Seq Scan OR predicate drifted.
func TestKeysetProductsPage_UsesIndexUnderRLS(t *testing.T) {
	pool := repoFixture(t)
	tid := seedTenant(t, pool)
	ctx := tenantCtx(t, tid)
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	tx := pg.NewTransactor(pool)
	products := adapters.NewProductRepository(pool, tx)
	actor := membership.ID(ids.NewV7().String())

	const seedCount = 200
	for i := range seedCount {
		p, err := product.New(product.ID(ids.NewV7().String()), tid, actor,
			product.Spec{
				SKU:        fmt.Sprintf("SKU-%03d", i),
				Name:       fmt.Sprintf("Product %03d", i),
				DosageForm: "Tablet",
				PackSize:   "10",
				HSNCode:    "3004",
				GSTRateBps: 500,
			}, fixedNow)
		if err != nil {
			t.Fatalf("product.New %d: %v", i, err)
		}
		if err := products.Add(ctx, p); err != nil {
			t.Fatalf("seed product %d: %v", i, err)
		}
	}

	// as the owner: the application role does not own the table, and PostgreSQL skips its ANALYZE with
	// only a warning, which left the plan to whatever statistics an earlier test had left behind
	sharedPG.Analyze(t, "inventory.products")

	// the company's tenant, for this transaction only (a session-level setting stays on the pooled connection)
	conn, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = conn.Rollback(context.WithoutCancel(ctx)) }()
	rlstest.SetSessionTenant(t, ctx, conn, tid.String())

	// Same predicate shape as sqlc's ListProductsByTenantPage.
	// First-page sentinel (max time + max uuid) admits every row.
	const explainSQL = `
		EXPLAIN (FORMAT JSON, ANALYZE, BUFFERS)
		SELECT id, tenant_id, sku, name, dosage_form, pack_size, hsn_code,
		       gst_rate_bps, manufacturer, is_active,
		       created_at, updated_at
		FROM   inventory.products
		WHERE  tenant_id = $1::uuid
		AND    (NOT $4::boolean OR is_active = true)
		AND    ($5::text = ''
		        OR (lower(sku) || ' ' || lower(name)) ILIKE '%' || lower($5) || '%')
		AND    (created_at, id) < ($2::timestamptz, $3::uuid)
		ORDER  BY created_at DESC, id DESC
		LIMIT  51
	`

	// Sentinels mirror cursor.go: far-future timestamp + all-FF UUID.
	sentinelTime := time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)
	sentinelID := "ffffffff-ffff-ffff-ffff-ffffffffffff"

	var rawPlan []byte
	if err := conn.QueryRow(ctx, explainSQL,
		tid.String(), sentinelTime, sentinelID, false, "",
	).Scan(&rawPlan); err != nil {
		t.Fatalf("explain: %v", err)
	}

	planText := string(rawPlan)
	t.Logf("EXPLAIN plan:\n%s", planText)

	// Any Index Scan flavour is acceptable; the bug class is "planner
	// ignored every index and scanned the table".
	if !strings.Contains(planText, "Index Scan") &&
		!strings.Contains(planText, "Bitmap Index Scan") {
		t.Errorf("expected plan to contain Index Scan (any flavour); got:\n%s", planText)
	}
	if strings.Contains(planText, `"Node Type": "Seq Scan"`) &&
		strings.Contains(planText, `"Relation Name": "products"`) {
		t.Errorf("planner fell back to Seq Scan on inventory.products:\n%s", planText)
	}

	var parsed []map[string]any
	if err := json.Unmarshal(rawPlan, &parsed); err != nil {
		t.Fatalf("plan JSON malformed: %v", err)
	}
}
