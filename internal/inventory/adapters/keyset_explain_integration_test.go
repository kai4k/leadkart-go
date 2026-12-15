//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
//   package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-justified — seeds thousands of rows in a few statements as the schema owner and
//   reads the plan of the product's keyset page; the repositories insert one aggregate at a time.

package adapters_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

// TestKeysetBatchesPage_UsesIndexUnderRLS asserts the per-product batch page, both
// shipped statements (no expiry, by expiry) walk idx_batches_product in order, under a custom and a generic plan,
// with no Sort and no Seq Scan — ADR 0061 amendment 1 (finding M7).
//
// It is a serial plan gate like the ledger and Home ones: it seeds the realistic table a plan is priced on
// (6 companies x 10 products x 1,000 batches, beside a tail of 200 small companies, analysed by SeedTail)
// and gives the shared tables back with their statistics. It once seeded one product of 200 batches
// through the repositories, in parallel with the package's other tests, and planned on whatever
// statistics the table held then: after a few small tests the table's last analyse had counted 3 rows,
// the planner priced the product at 1 row, and a Seq Scan was the cheaper plan (found 2026-12-16 running
// the gate with -run "Keyset|SourceKey"; the full package happened to have bigger statistics by then).
//
// The seed is a product the page does not exhaust: a walk whose remaining rows fit in the page is
// planned (rightly) as a bitmap scan and a Sort of those few rows, bounded by the page.
func TestKeysetBatchesPage_UsesIndexUnderRLS(t *testing.T) {
	ctx := t.Context()
	owner := seedOwner(t, "kt", 206, "inventory.batches")
	// 6 companies x 10 products x 1,000 batches (a product the page does not exhaust), month ends 200 apart, half without an expiry (an import not yet filled: two pages of them)
	_, err := owner.Exec(ctx, `INSERT INTO inventory.batches (id, product_id, tenant_id, batch_number, manufacture_date, expiry_date,
			manufacturer_name, manufacturing_licence_number, mrp_paise, purchase_price_paise, quantity_on_hand, created_at, updated_at, created_by_membership_id)
		SELECT md5('kb' || g)::uuid, md5('kp' || (g / 1000))::uuid, md5('kt' || ((g / 1000) % 6))::uuid, 'LOT-' || g,
		       DATE '2026-01-01', CASE WHEN g % 2 = 0 THEN NULL ELSE (date_trunc('month', DATE '2028-01-01') + (g % 200 + 1) * interval '1 month' - interval '1 day')::date END, 'Acme', 'ML-1', 100, 50, 10, now(), now(), gen_random_uuid()
		FROM generate_series(0, 59999) g`)
	require.NoError(t, err)
	// beside a long tail of 200 small companies (md5('kt' || 6..205)), 3 batches each, as a SaaS table holds
	pgtest.SeedTail(t, owner, pgtest.Tail{Seed: "kt", From: 6, To: 205, Each: 3, Like: pgtest.Company("kt", 0)}, "inventory.batches") // and analysed
	var tid, productID uuid.UUID
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('kt0')::uuid, md5('kp0')::uuid`).Scan(&tid, &productID))

	// every shipped statement of the page, as the repository sends it (the dated walk twice: from the top, and
	// after a cursor in the middle of the product), under a custom and a generic plan
	noExpiry := pgtest.ShippedStatement(t, "sql/batches.sql", "ListBatchesWithoutExpiryPage")
	byExpiry := pgtest.ShippedStatement(t, "sql/batches.sql", "ListBatchesByExpiryPage")
	middle := expiry.MonthEnd(2040, time.March)
	for name, c := range map[string]struct {
		st   pgtest.Statement
		args []any
	}{
		"no expiry": {noExpiry, noExpiry.Args(t, []any{productID}, map[string]any{"cursor_id": uuid.Max, "limit": 51})},
		"dated, first page": {byExpiry, byExpiry.Args(t, []any{productID}, map[string]any{
			"min_expiry": time.Date(1900, 1, 1, 0, 0, 0, 0, time.UTC), "cursor_expiry_date": pagination.FirstPageSortValue(), "cursor_id": uuid.Max, "limit": 51})},
		"dated, after a cursor": {byExpiry, byExpiry.Args(t, []any{productID}, map[string]any{
			"min_expiry": expiry.MonthEnd(2028, time.June), "cursor_expiry_date": middle, "cursor_id": uuid.Max, "limit": 51})},
	} {
		for mode, plan := range c.st.PlanBoth(t, sharedPG.Pool(), tid.String(), c.args...) {
			require.Equal(t, []string{"idx_batches_product"}, pgtest.IndexNames(plan), "%s, %s plan reads another index:\n%s", name, mode, plan)
			require.NotContains(t, plan, `"Node Type": "Seq Scan"`, "%s, %s plan scans the table:\n%s", name, mode, plan)
			require.NotContains(t, plan, `"Node Type": "Sort"`, "%s, %s plan sorts the product's batches instead of walking the index in order:\n%s", name, mode, plan)
		}
	}
}
