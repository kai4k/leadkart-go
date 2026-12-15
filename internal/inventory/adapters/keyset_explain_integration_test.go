//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
//   package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-justified — seeds thousands of rows in a few statements as the schema owner and
//   reads the plan of the product's keyset page; the repositories insert one aggregate at a time.

package adapters_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

// TestKeysetBatchesPage_UsesIndexUnderRLS asserts the per-product keyset
// query plans as an Index Scan against the product's batch indexes
// (product_id, expiry_date, id) — ADR 0061 amendment 1 (finding M7).
//
// It is a serial plan gate like the ledger and Home ones: it seeds the realistic table a plan is priced on
// (6 companies x 10 products x 200 batches, beside a tail of 200 small companies, analysed by SeedTail)
// and gives the shared tables back with their statistics. It once seeded one product of 200 batches
// through the repositories, in parallel with the package's other tests, and planned on whatever
// statistics the table held then: after a few small tests the table's last analyse had counted 3 rows,
// the planner priced the product at 1 row, and a Seq Scan was the cheaper plan (found 2026-12-16 running
// the gate with -run "Keyset|SourceKey"; the full package happened to have bigger statistics by then).
func TestKeysetBatchesPage_UsesIndexUnderRLS(t *testing.T) {
	ctx := t.Context()
	owner := seedOwner(t, "kt", 206, "inventory.batches")
	// 6 companies x 10 products x 200 batches, one month end apart (200 distinct expiry dates per product)
	_, err := owner.Exec(ctx, `INSERT INTO inventory.batches (id, product_id, tenant_id, batch_number, manufacture_date, expiry_date,
			manufacturer_name, manufacturing_licence_number, mrp_paise, purchase_price_paise, quantity_on_hand, created_at, updated_at, created_by_membership_id)
		SELECT md5('kb' || g)::uuid, md5('kp' || (g / 200))::uuid, md5('kt' || ((g / 200) % 6))::uuid, 'LOT-' || g,
		       DATE '2026-01-01', (date_trunc('month', DATE '2028-01-01') + (g % 200 + 1) * interval '1 month' - interval '1 day')::date, 'Acme', 'ML-1', 100, 50, 10, now(), now(), gen_random_uuid()
		FROM generate_series(0, 11999) g`)
	require.NoError(t, err)
	// beside a long tail of 200 small companies (md5('kt' || 6..205)), 3 batches each, as a SaaS table holds
	pgtest.SeedTail(t, owner, pgtest.Tail{Seed: "kt", From: 6, To: 205, Each: 3, Like: pgtest.Company("kt", 0)}, "inventory.batches") // and analysed
	var tid, productID uuid.UUID
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('kt0')::uuid, md5('kp0')::uuid`).Scan(&tid, &productID))

	// The company's tenant, set for this transaction only (a session-level setting would stay on the
	// pooled connection); production RLS picks the same index because product_id is the leading column.
	dbtx, err := sharedPG.Pool().Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = dbtx.Rollback(context.WithoutCancel(ctx)) }()
	rlstest.SetSessionTenant(t, ctx, dbtx, tid.String())

	const explainSQL = `
		EXPLAIN (FORMAT JSON, ANALYZE, BUFFERS)
		SELECT id, product_id, tenant_id, batch_number, manufacture_date, expiry_date,
		       manufacturer_name, manufacturing_licence_number,
		       mrp_paise, purchase_price_paise, quantity_on_hand, version,
		       created_at, updated_at
		FROM   inventory.batches
		WHERE  product_id = $1::uuid
		  AND  (expiry_date, id) < ($2::date, $3::uuid)
		ORDER  BY expiry_date DESC, id DESC
		LIMIT  51
	`
	sentinelExpiry := time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)
	sentinelID := "ffffffff-ffff-ffff-ffff-ffffffffffff"

	var rawPlan []byte
	if err := dbtx.QueryRow(ctx, explainSQL, productID.String(), sentinelExpiry, sentinelID).Scan(&rawPlan); err != nil {
		t.Fatalf("explain: %v", err)
	}
	planText := string(rawPlan)
	t.Logf("EXPLAIN plan:\n%s", planText)

	// Guard: any index scan is acceptable; the bug class is "planner
	// ignored every index". At 200 rows the planner may pick
	// uq_batches_product_number (also product_id-leading) instead
	// of idx_batches_product — both are correct.
	if !strings.Contains(planText, "Index Scan") &&
		!strings.Contains(planText, "Bitmap Index Scan") {
		t.Errorf("expected plan to contain Index Scan (any flavour); got:\n%s", planText)
	}
	if strings.Contains(planText, `"Node Type": "Seq Scan"`) &&
		strings.Contains(planText, `"Relation Name": "batches"`) {
		t.Errorf("planner fell back to Seq Scan on inventory.batches:\n%s", planText)
	}

	var parsed []map[string]any
	if err := json.Unmarshal(rawPlan, &parsed); err != nil {
		t.Fatalf("plan JSON malformed: %v", err)
	}
}
