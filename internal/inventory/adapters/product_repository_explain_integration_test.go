//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
//   package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-reason — seeds thousands of rows in a few statements as the schema owner and reads the
//   plan of the shipped statement; the repositories insert one aggregate at a time.

package adapters_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

// TestKeysetProductsPage_UsesIndexUnderRLS asserts the SHIPPED per-tenant keyset read
// (ListProductsByTenantPage, as the file internal/inventory/adapters/sql/products.sql states it) is an ordered
// index read of idx_products_tenant_created_keyset (tenant_id, created_at DESC, id DESC) — ADR 0038 — under a
// custom and a generic plan, from the first page and from a cursor in the middle of the company's rows, and
// that it sorts nothing: the index provides the ORDER BY. Regression: the planner fell back to Seq Scan and a
// Sort of the whole company, or the predicate drifted from the statement the repository runs.
//
// The gate seeds the realistic table it prices a plan on (6 companies x 200 products, beside a tail of 200
// small companies, both analysed by SeedTail). It once seeded 200 products through the repository, in the
// package's other tests' shadow: the planner is right to sort 200 rows on a table that small, so the gate
// asserted a plan no production table produces (found 2026-12-23: the generic plan Seq Scanned and sorted).
func TestKeysetProductsPage_UsesIndexUnderRLS(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	owner := seedOwner(t, "pt", 206, "inventory.products")
	// 6 companies x 200 products, one created_at a minute apart inside each company (the keyset's sort value)
	_, err := owner.Exec(ctx, `INSERT INTO inventory.products (id, tenant_id, sku, name, dosage_form, pack_size, hsn_code,
			gst_rate_bps, manufacturer, is_active, created_by_membership_id, created_at, updated_at)
		SELECT md5('pp' || p || '-' || j)::uuid, md5('pt' || p)::uuid, 'SKU-' || p || '-' || j, 'Product ' || p || '-' || j,
		       'Tablet', '10', '3004', 500, 'Acme', true, gen_random_uuid(),
		       timestamptz '2026-01-01' + (j * interval '1 minute'), timestamptz '2026-01-01' + (j * interval '1 minute')
		FROM generate_series(0, 5) p CROSS JOIN generate_series(0, 199) j`)
	require.NoError(t, err)
	// beside a long tail of 200 small companies (md5('pt' || 6..205)), 3 products each, as a SaaS table holds
	pgtest.SeedTail(t, owner, pgtest.Tail{Seed: "pt", From: 6, To: 205, Each: 3, Like: pgtest.Company("pt", 0)}, "inventory.products")
	var tid uuid.UUID
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('pt0')::uuid`).Scan(&tid))
	var midID uuid.UUID
	var midCreatedAt time.Time
	require.NoError(t, owner.QueryRow(ctx, `SELECT id, created_at FROM inventory.products WHERE tenant_id = $1
		ORDER BY created_at DESC, id DESC OFFSET 100 LIMIT 1`, tid).Scan(&midID, &midCreatedAt))

	st := pgtest.ShippedStatement(t, "sql/products.sql", "ListProductsByTenantPage")
	for name, cursor := range map[string]struct {
		at time.Time
		id uuid.UUID
	}{
		"first page": {pagination.FirstPageSortValue(), uuid.Max},
		"mid cursor": {midCreatedAt, midID},
	} {
		// the repository's own bounds (an empty cursor sends the sentinels)
		args := st.Args(t, []any{tid.String()}, map[string]any{
			"active_only":       false,
			"search":            "",
			"cursor_created_at": pgconv.PgRequiredTimestamp(cursor.at),
			"cursor_id":         pgconv.PgUUID(cursor.id),
			"limit":             51,
		})
		for mode, plan := range st.PlanBoth(t, sharedPG.Pool(t), tid.String(), args...) {
			require.NotContains(t, plan, `"Node Type": "Seq Scan"`, "%s plan, %s, scans the whole table:\n%s", mode, name, plan)
			require.Contains(t, plan, "idx_products_tenant_created_keyset", "%s plan, %s, does not use the keyset index:\n%s", mode, name, plan)
			require.NotContains(t, plan, `"Node Type": "Sort"`, "%s plan, %s, sorts what the index already orders:\n%s", mode, name, plan)
		}
	}
}
