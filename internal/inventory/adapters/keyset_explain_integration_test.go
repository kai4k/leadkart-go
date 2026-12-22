//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() (cancelled when the test ends) against the
//   package's shared testcontainer, whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.
// arch-test:raw-sql-reason — seeds thousands of rows in a few statements as the schema owner and
//   reads the plan of the shipped statement; the repositories insert one aggregate at a time.

package adapters_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

// batchPageSizes are the sizes of a product's two regions (batches without an expiry, dated ones) the gate
// plans: from under a page to several pages, whatever the table's statistics make of them.
var batchPageSizes = []int{30, 75, 150, 300}

// readBack is the key the walked batches are read back by under each plan: batches_pkey and uq_batches_id_tenant
// tie on B-tree height, and the custom and the generic plan break the tie differently (a change is a plan
// change to judge).
var readBack = map[string]string{"custom": "batches_pkey", "generic": "uq_batches_id_tenant"}

// TestKeysetBatchesPage_UsesIndexUnderRLS asserts a product's batch page (the shipped statement
// ListBatchesByProductPage) is a recursive walk of LIMIT 1 seeks down idx_batches_product, under a custom and
// a generic plan, for products of every size in [batchPageSizes] (a region of 30, 75, 150 and 300 batches),
// from the first page and from a cursor in each region: every read of the index a seek under a Limit (never a
// bitmap or Seq Scan of the product's batches), the keysets in the seeks' Index Cond, and the only sort the
// walked keys' (pgtest.RequireSeekWalk).
//
// Why seeks and not two ordered scans with a LIMIT: the planner prices a product's rows at the table's
// frequency times the company's share (the row-security predicate cannot be folded), so a product of up to a
// few hundred batches is estimated near a page, and reading them all through a bitmap scan and sorting them
// prices under the ordered walk. The first form of this statement did exactly that at 30, 75 and 150 batches a
// region (a gate seeded at 1,000 a product passed and certified nothing for them). A seek reads one row
// whatever the product's size (purchase lane PL, finding C-1).
//
// It is a serial plan gate like the ledger and Home ones: it seeds the realistic table a plan is priced on
// (6 companies x 4 products, beside a tail of 200 small companies, analysed by SeedTail) and gives the
// shared tables back with their statistics. It once seeded one product through the repositories, in parallel
// with the package's other tests, and planned on whatever statistics the table held then (found 2026-12-16 running
// the gate with -run "Keyset|SourceKey": the last analyse had counted 3 rows, the planner priced the product
// at 1 row, and a Seq Scan was the cheaper plan).
func TestKeysetBatchesPage_UsesIndexUnderRLS(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	owner := seedOwner(t, "kt", 206, "inventory.batches")
	// 6 companies x 4 products, one of each size: a region (without an expiry, dated) holds that many
	// batches, alternating by row; the dated ones are month ends 200 apart
	_, err := owner.Exec(ctx, `INSERT INTO inventory.batches (id, product_id, tenant_id, batch_number, manufacture_date, expiry_date,
			manufacturer_name, manufacturing_licence_number, mrp_paise, purchase_price_paise, quantity_on_hand, created_at, updated_at, created_by_membership_id)
		SELECT md5('kb' || p || '-' || j)::uuid, md5('kp' || p)::uuid, md5('kt' || (p / 4))::uuid, 'LOT-' || p || '-' || j,
		       DATE '2026-01-01',
		       CASE WHEN j % 2 = 0 THEN NULL
		            ELSE (date_trunc('month', DATE '2028-01-01') + (j / 2 % 200 + 1) * interval '1 month' - interval '1 day')::date END,
		       'Acme', 'ML-1', 100, 50, 10, now(), now(), gen_random_uuid()
		FROM generate_series(0, 23) p
		CROSS JOIN LATERAL generate_series(0, 2 * (ARRAY[30, 75, 150, 300])[p % 4 + 1] - 1) j`)
	require.NoError(t, err)
	// beside a long tail of 200 small companies (md5('kt' || 6..205)), 3 batches each, as a SaaS table holds
	pgtest.SeedTail(t, owner, pgtest.Tail{Seed: "kt", From: 6, To: 205, Each: 3, Like: pgtest.Company("kt", 0)}, "inventory.batches") // and analysed
	var tid uuid.UUID
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5('kt0')::uuid`).Scan(&tid))

	st := pgtest.ShippedStatement(t, "sql/batches.sql", "ListBatchesByProductPage")
	const page = 51 // the reader's limit: a page of 50 and the row that says there is more
	for i, size := range batchPageSizes {
		var productID uuid.UUID
		require.NoError(t, owner.QueryRow(ctx, `SELECT md5('kp' || $1::int)::uuid`, i).Scan(&productID))
		// the cursors: the middle of the no-expiry region, and of the dated one
		var noExpiryMid, datedMid uuid.UUID
		var datedMidExpiry time.Time
		require.NoError(t, owner.QueryRow(ctx, `SELECT id FROM inventory.batches WHERE product_id = $1 AND expiry_date IS NULL
			ORDER BY id DESC OFFSET $2 LIMIT 1`, productID, size/2).Scan(&noExpiryMid))
		require.NoError(t, owner.QueryRow(ctx, `SELECT id, expiry_date FROM inventory.batches WHERE product_id = $1 AND expiry_date IS NOT NULL
			ORDER BY expiry_date DESC, id DESC OFFSET $2 LIMIT 1`, productID, size/2).Scan(&datedMid, &datedMidExpiry))
		sellable := expiry.MonthEnd(2028, time.March)
		for name, c := range map[string]struct {
			after          uuid.UUID // the no-expiry walk's cursor id (uuid.Nil: dated cursor)
			expiry         time.Time
			id             uuid.UUID
			includeExpired bool

			noExpiryKey, datedKey string
		}{
			"first page":                   {uuid.Max, pagination.FirstPageSortValue(), uuid.Max, true, "id <", "ROW(expiry_date, id) <"},
			"first page, sellable only":    {uuid.Max, pagination.FirstPageSortValue(), uuid.Max, false, "id <", "ROW(expiry_date, id) <"},
			"cursor in the no-expiry part": {noExpiryMid, pagination.FirstPageSortValue(), uuid.Max, true, "id <", "ROW(expiry_date, id) <"},
			"cursor in the dated part":     {uuid.Nil, datedMidExpiry, datedMid, false, "id <", "ROW(expiry_date, id) <"},
		} {
			min := pgconv.PgDateBeforeAll()
			if !c.includeExpired {
				min = pgconv.PgDate(sellable)
			}
			args := st.Args(t, nil, map[string]any{
				"product_id": productID, "no_expiry_cursor_id": c.after, "min_expiry": min,
				"cursor_expiry_date": c.expiry, "cursor_id": c.id, "limit": page,
			})
			for mode, plan := range st.PlanBoth(t, sharedPG.Pool(t), tid.String(), args...) {
				t.Run(fmt.Sprintf("%d per region/%s/%s", size, name, mode), func(t *testing.T) { // arch-test:serial — shares the seeded tenant and one pooled connection
					pgtest.RequireSeekWalk(t, plan, "idx_batches_product", []string{c.noExpiryKey, c.datedKey}, readBack[mode])
				})
			}
		}
	}
}
