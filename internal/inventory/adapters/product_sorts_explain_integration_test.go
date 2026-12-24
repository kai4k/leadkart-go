//go:build integration

// arch-test:no-timeout-needed — per-test clone database; the companies are seeded by bulk statements as the schema owner,
// on t.Context().

package adapters_test

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg/rlstest"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// Each name and stock order of the medicines list (ADR 0089) is a walk of its own ordered index: the keyset is in
// the Index Cond and there is no Sort. The name walk reads one row per step, so it is held to its page and its scan
// budget; a walk of the facts or of the batches also probes its medicine each step by its key, never by a scan or a
// hash of the medicines. The gated company holds 8,000 medicines (one in
// ten with no sellable batch), beside four of 3,000 and a tail of 5,000 companies of one medicine each.
func TestProductSorts_UseTheirIndexes(t *testing.T) {
	t.Parallel()
	const seed = "psw"
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	tail := pgtest.Tail{Seed: seed, From: 5, To: 5004, Each: 1, Like: pgtest.Company(seed, 0)}
	// The pages these walks are priced on are the pages this seed writes, so the gate takes the tables' storage too:
	// TRUNCATE, so the walks below are priced on the live size and not on pages a clone inherited from the template.
	for _, stmt := range []string{
		`SET session_replication_role = replica`,
		// medicine g of the gated company when g < 8,000, else of one of the four others
		`INSERT INTO inventory.products (id, tenant_id, sku, name, dosage_form, pack_size, hsn_code, gst_rate_bps, created_at, updated_at, created_by_membership_id)
		   SELECT md5($1::text || 'p' || g)::uuid, md5($1::text || CASE WHEN g < 8000 THEN 0 ELSE 1 + g % 4 END)::uuid, 'SKU-' || g,
		          'Product ' || md5(g::text), 'Tablet', '10x10', '3004', 500, now(), now(), gen_random_uuid()
		   FROM generate_series(0, 19999) g`,
		`INSERT INTO inventory.product_stock_facts (tenant_id, product_id, on_hand, stock_value_paise, quarantined_qty, updated_at)
		   SELECT md5($1::text || CASE WHEN g < 8000 THEN 0 ELSE 1 + g % 4 END)::uuid, md5($1::text || 'p' || g)::uuid, (g * 37) % 400,
		          ((g * 41) % 1000) * 100, 0, now()
		   FROM generate_series(0, 19999) g`,
		`INSERT INTO inventory.batches (id, product_id, tenant_id, batch_number, manufacture_date, expiry_date, manufacturer_name,
		        manufacturing_licence_number, mrp_paise, purchase_price_paise, quantity_on_hand, created_at, updated_at, created_by_membership_id)
		   SELECT md5($1::text || 'b' || g)::uuid, md5($1::text || 'p' || g)::uuid, md5($1::text || CASE WHEN g < 8000 THEN 0 ELSE 1 + g % 4 END)::uuid,
		          'LOT-' || g, DATE '2026-01-01', (date_trunc('month', DATE '2027-01-01' + (g * 7) % 900) + INTERVAL '1 month - 1 day')::date, 'Acme', 'ML-1', CASE WHEN g % 10 = 3 THEN NULL ELSE 1000 END, 500, (g * 37) % 400, now(), now(), gen_random_uuid()
		   FROM generate_series(0, 19999) g`,
		// medicine 0 of the gated company was received 200 more times: mostly sold out, so a step's probe of its earlier
		// batches must not read them.
		`INSERT INTO inventory.batches (id, product_id, tenant_id, batch_number, manufacture_date, expiry_date, manufacturer_name,
		        manufacturing_licence_number, mrp_paise, purchase_price_paise, quantity_on_hand, created_at, updated_at, created_by_membership_id)
		   SELECT md5($1::text || 'm' || g)::uuid, md5($1::text || 'p0')::uuid, md5($1::text || '0')::uuid, 'MULTI-' || g, DATE '2026-01-01',
		          (date_trunc('month', DATE '2027-01-01' + make_interval(months => g % 30)) + INTERVAL '1 month - 1 day')::date, 'Acme', 'ML-1', 1000, 500,
		          CASE WHEN g % 20 = 0 THEN 10 ELSE 0 END, now(), now(), gen_random_uuid()
		   FROM generate_series(0, 199) g`,
		`ANALYZE inventory.products`,
		`ANALYZE inventory.batches`,
		`ANALYZE inventory.product_stock_facts`,
	} {
		var args []any
		if strings.Contains(stmt, "$1") {
			args = []any{seed}
		}
		_, err := owner.Exec(ctx, stmt, args...)
		require.NoError(t, err, stmt)
	}
	pgtest.Seeded(t, owner, "inventory.product_stock_facts") // the seed above analysed it
	pgtest.Seeded(t, owner, "inventory.batches")
	pgtest.SeedTail(t, owner, tail, "inventory.products") // and analysed

	tid := pgtest.Company(seed, 0)
	day := time.Now().UTC().Truncate(24 * time.Hour)
	later := day.AddDate(1, 0, 0)

	for _, s := range []struct {
		name, statement, index, keyset string
		desc, products                 bool // products: the walk reads the medicines themselves, one row per step
		first, later                   map[string]any
	}{
		{"name:asc", "WalkProductsByNameAsc", "idx_inventory_products_tenant_name_key", "ROW(name_key, id) >", false, true,
			map[string]any{"cursor_text": ""}, map[string]any{"cursor_text": "product 8", "cursor_id": uuid.NewString()}},
		{"on_hand:desc", "WalkProductsByOnHandDesc", "idx_inventory_product_stock_facts_tenant_on_hand", "ROW(on_hand, product_id) <", true, false,
			map[string]any{"cursor_num": pagination.FirstPageNum(true)}, map[string]any{"cursor_num": 200, "cursor_id": uuid.NewString()}},
		{"on_hand:asc", "WalkProductsByOnHandAsc", "idx_inventory_product_stock_facts_tenant_on_hand", "ROW(on_hand, product_id) >", false, false,
			map[string]any{"cursor_num": pagination.FirstPageNum(false)}, map[string]any{"cursor_num": 200, "cursor_id": uuid.NewString()}},
		{"stock_value:desc", "WalkProductsByStockValueDesc", "idx_inventory_product_stock_facts_tenant_stock_value", "ROW(stock_value_paise, product_id) <", true, false,
			map[string]any{"cursor_num": pagination.FirstPageNum(true)}, map[string]any{"cursor_num": 50000, "cursor_id": uuid.NewString()}},
		{"nearest_expiry:asc", "WalkProductsByNearestExpiryAsc", "idx_inventory_batches_tenant_sellable_expiry", "ROW(expiry_date, product_id) >", false, false,
			map[string]any{"cursor_date": day.AddDate(-100, 0, 0)}, map[string]any{"cursor_date": later, "cursor_id": uuid.NewString()}},
		{"nearest_expiry:asc without", "WalkProductsByNearestExpiryNullsAsc", "product_stock_facts_pkey", "product_id >", false, false,
			map[string]any{}, map[string]any{"cursor_id": "80000000-0000-0000-0000-000000000000"}},
	} {
		var rows []pgtest.SortGateRow
		for name, set := range map[string]map[string]any{
			"as it opens":  s.first,
			"a later page": s.later,
		} {
			named := map[string]any{"walk_tenant": tid, "include_active": true, "include_inactive": true, "search": "", "categories": nil,
				"dosage_forms": nil, "manufacturers": nil, "schedule_ids": nil, "gst_rate_ids": nil, "hsn_prefix": "", "own_brand": false,
				"out_of_stock": false, "min_sellable": day, "low_stock": false, "expiring_filter": false, "expiring_upper": day, "quarantined": false,
				"missing": "", "scan_budget": pagination.ScanBudget, "page_size": 51, "has_residual": false, "cursor_id": uuid.Max.String()}
			if !s.desc {
				named["cursor_id"] = uuid.Nil.String()
			}
			maps.Copy(named, s.first)
			maps.Copy(named, set)
			r := pgtest.SortGateRow{Name: s.name + "/" + name, Statement: pgtest.ShippedStatement(t, "sql/product_walks.sql", s.statement),
				Named: named, Tenant: tid, Modes: []pgtest.PlanMode{pgtest.Custom}, WantIndexes: []string{s.index},
				WantIndexCond: map[string]string{s.index: s.keyset}, MinMatched: 1}
			if !s.products {
				r.WantIndexes = append(r.WantIndexes, "uq_products_id_tenant") // the step's medicine
				r.PlanChecks = []func(testing.TB, pgtest.PlanMode, string){probesByKey}
				if strings.Contains(s.statement, "NearestExpiry") {
					r.WantIndexes = append(r.WantIndexes, "idx_inventory_batches_tenant_product_sellable") // the step's earlier batches
					named["has_residual"] = true                                                           // as production runs it
				}
			}
			if s.products {
				r.ScanBudget, r.StepsColumn, r.PageReads = pagination.ScanBudget, "scanned", 51
			}
			rows = append(rows, r)
		}
		if s.statement == "WalkProductsByNearestExpiryAsc" {
			// the expiring filter bounds the seek, so the walk ends at the window's last expiry
			expiring := rows[0]
			named := maps.Clone(expiring.Named)
			maps.Copy(named, s.first)
			named["cursor_id"], named["expiring_filter"], named["expiring_upper"] = uuid.Nil.String(), true, day.AddDate(0, 6, 0)
			expiring.Name, expiring.Named = s.name+"/the expiring filter", named
			expiring.PlanChecks = append(slices.Clone(expiring.PlanChecks), boundedAbove(s.index))
			rows = append(rows, expiring)
		}
		if s.products {
			named := maps.Clone(rows[0].Named)
			named["search"], named["has_residual"] = "zz-nothing", true
			spent := rows[0]
			spent.Name, spent.Named, spent.MinMatched, spent.PageReads, spent.ScanAtLeast = s.name+"/a search that matches nothing", named, 0, 0, pagination.ScanBudget
			rows = append(rows, spent)
		}
		t.Run(s.name, func(t *testing.T) { // arch-test:serial — shares one seeded company
			pgtest.SortGate(t, sharedPG.Pool(t), rows)
		})
	}

	t.Run("the export's count", func(t *testing.T) { // arch-test:serial — shares one seeded company
		gateCappedCount(t, "sql/products.sql", "CountProductsCapped", tid, map[string]any{
			"include_active": true, "include_inactive": true, "search": "", "categories": nil, "dosage_forms": nil, "manufacturers": nil,
			"schedule_ids": nil, "gst_rate_ids": nil, "hsn_prefix": "", "own_brand": false, "out_of_stock": false, "min_sellable": day,
			"low_stock": false, "expiring_filter": false, "expiring_upper": day, "quarantined": false, "missing": "",
		})
	})

	ids := make([]string, 51)
	for i := range ids {
		ids[i] = uuid.NewString()
	}
	t.Run("the page's rows by id", func(t *testing.T) { // arch-test:serial — shares one seeded company
		pgtest.SortGate(t, sharedPG.Pool(t), []pgtest.SortGateRow{{Name: "by id", Statement: pgtest.ShippedStatement(t, "sql/products.sql", "ListProductStockByIDs"),
			Named: map[string]any{"tenant_id": tid, "ids": ids, "min_sellable": day}, Tenant: tid, Modes: []pgtest.PlanMode{pgtest.Custom},
			WantIndexes: []string{"uq_batches_product_number", "uq_products_id_tenant"}}})
	})
}

// gateCappedCount holds the count an export's ask runs before it stores a request (ADR 0094) to a capped read of an
// index, under the custom and the generic plan: no scan of a table and no sort.
func gateCappedCount(t *testing.T, file, name, tenant string, params map[string]any) {
	t.Helper()
	ctx := t.Context()
	st := pgtest.ShippedStatement(t, file, name)
	params["tenant_id"], params["row_cap"] = tenant, tablehttp.MaxExportRows+1
	args := st.Args(t, nil, params)
	for mode, plan := range map[string]func(pgx.Tx) (string, error){
		"custom":  func(dbtx pgx.Tx) (string, error) { return st.Plan(ctx, dbtx, args...) },
		"generic": func(dbtx pgx.Tx) (string, error) { return st.GenericPlan(ctx, dbtx, args...) },
	} {
		dbtx, err := sharedPG.Pool(t).Begin(ctx)
		require.NoError(t, err)
		rlstest.SetSessionTenant(t, ctx, dbtx, tenancy.ID(tenant))
		got, err := plan(dbtx)
		require.NoError(t, dbtx.Rollback(context.WithoutCancel(ctx)))
		require.NoError(t, err)
		what := fmt.Sprintf("%s %s plan:\n%s", name, mode, got)
		require.Contains(t, got, `"Node Type": "Limit"`, what)
		require.NotContains(t, got, `"Node Type": "Seq Scan"`, what)
		require.NotContains(t, got, `Sort"`, what)
		require.NotEmpty(t, pgtest.IndexNames(got), what)
	}
}

// probesByKey fails a plan that reads a table whole or hashes it: every step of these walks is a key lookup.
func probesByKey(t testing.TB, mode pgtest.PlanMode, plan string) {
	t.Helper()
	assert.NotContains(t, plan, "Seq Scan", "%s plan", mode)
	assert.NotContains(t, plan, "Hash Join", "%s plan", mode)
}

// boundedAbove fails a plan whose read of the walk's index has no upper expiry bound.
func boundedAbove(index string) func(testing.TB, pgtest.PlanMode, string) {
	return func(t testing.TB, mode pgtest.PlanMode, plan string) {
		t.Helper()
		bounded := false
		pgtest.ParsePlan(t, plan).Walk(func(n pgtest.PlanNode) {
			bounded = bounded || (n.IndexName == index && strings.Contains(n.IndexCond, "expiry_date <="))
		})
		assert.True(t, bounded, "%s plan has no upper bound on %s:\n%s", mode, index, plan)
	}
}
