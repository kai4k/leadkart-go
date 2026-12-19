//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; the companies are seeded by bulk statements as the schema owner,
// on t.Context().
// arch-test:raw-sql-justified — seeds 30,000 batches, their medicines and a tail of 5,000 small companies in bulk
// statements as the schema owner (foreign keys off: the plan, not the product graph, is under test) for realistic statistics.

package adapters_test

import (
	"context"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
)

// The batch register (ADR 0089) reads each sort as a walk of its own ordered index under the list scan budget: a recursive
// LIMIT 1 seek per index entry, the filters the index does not serve residual on the row each seek returns, at most
// scan_budget + 1 entries read, never a Sort. The gated company holds 15,000 batches of 500 medicines (one in ten undated),
// beside four companies of 3,750 batches and a tail of 5,000 companies of one batch each.
func TestBatchRegister_UsesItsIndexPerSort(t *testing.T) {
	const seed = "brg"
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	tail := pgtest.Tail{Seed: seed, From: 5, To: 5004, Each: 1, Like: pgtest.Company(seed, 0)}
	companies := pgtest.Rows{Where: `tenant_id IN (SELECT md5($1::text || g)::uuid FROM generate_series(0, 4) g)`, Args: []any{seed}}
	batchRows, productRows := companies, companies
	batchRows.Table, productRows.Table = "inventory.batches", "inventory.products"
	sharedPG.GiveBack(t, batchRows, productRows, tail.Rows("inventory.batches"))
	for _, stmt := range []string{
		`SET session_replication_role = replica`,
		`INSERT INTO inventory.products (id, tenant_id, sku, name, dosage_form, pack_size, hsn_code, gst_rate_bps, created_at, updated_at, created_by_membership_id)
		   SELECT md5($1::text || 'p' || c || '-' || g)::uuid, md5($1::text || c)::uuid, 'SKU-' || c || '-' || g, 'Product ' || g, 'Tablet', '10x10', '3004', 500,
		          now(), now(), gen_random_uuid()
		   FROM generate_series(0, 4) c CROSS JOIN generate_series(0, 499) g`,
		// batch g of the gated company when g < 15,000, else of one of the four others; one in ten undated, one in fifty
		// quarantined, one in ten or so from the maker asked for
		`INSERT INTO inventory.batches (id, product_id, tenant_id, batch_number, manufacture_date, expiry_date, manufacturer_name,
		        manufacturing_licence_number, mrp_paise, purchase_price_paise, quantity_on_hand, quantity_quarantined, created_at, updated_at, created_by_membership_id)
		   SELECT md5($1::text || 'b' || g)::uuid,
		          md5($1::text || 'p' || CASE WHEN g < 15000 THEN 0 ELSE 1 + g % 4 END || '-' || (g % 500))::uuid,
		          md5($1::text || CASE WHEN g < 15000 THEN 0 ELSE 1 + g % 4 END)::uuid, 'LOT-' || g, DATE '2026-01-01',
		          CASE WHEN g % 10 = 3 THEN NULL ELSE (date_trunc('month', DATE '2027-01-01' + (g * 7) % 900) + INTERVAL '1 month - 1 day')::date END,
		          CASE WHEN g % 10 = 7 OR g % 100 = 3 THEN 'Acme' ELSE 'Maker ' || (g % 40) END, 'ML-1', 1000, 500, (g * 37) % 400,
		          CASE WHEN g % 50 = 1 AND (g * 37) % 400 > 0 THEN 1 ELSE 0 END,
		          now() - (g || ' minutes')::interval, now(), gen_random_uuid()
		   FROM generate_series(0, 29999) g`,
		`ANALYZE inventory.products`,
		`ANALYZE inventory.batches`,
	} {
		var args []any
		if strings.Contains(stmt, "$1") {
			args = []any{seed}
		}
		_, err := owner.Exec(ctx, stmt, args...)
		require.NoError(t, err, stmt)
	}
	pgtest.Seeded(t, owner, "inventory.products")        // the seed above analysed it
	pgtest.SeedTail(t, owner, tail, "inventory.batches") // and analysed

	tid := pgtest.Company(seed, 0)
	var product string
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5($1::text || 'p0-17')::uuid::text`, seed).Scan(&product))
	day := time.Now().UTC().Truncate(24 * time.Hour)
	later := day.AddDate(1, 0, 0)

	for _, s := range []struct {
		name, statement, index, keyset string
		desc                           bool
		later                          map[string]any
		dates                          bool // the expiry bounds are this walk's own index's
		first                          map[string]any
	}{
		{"expiry:asc", "WalkBatchesByExpiryAsc", "idx_inventory_batches_tenant_expiry", "ROW(expiry_date, id) >", false,
			map[string]any{"cursor_date": later, "cursor_id": uuid.NewString()}, true, map[string]any{"cursor_date": day.AddDate(-100, 0, 0)}},
		{"expiry:asc undated", "WalkBatchesByExpiryNullsAsc", "idx_inventory_batches_tenant_undated", "id >", false,
			map[string]any{"cursor_id": "80000000-0000-0000-0000-000000000000"}, false, nil},
		{"quantity:desc", "WalkBatchesByQuantityDesc", "idx_inventory_batches_tenant_quantity", "ROW(quantity_on_hand, id) <", true,
			map[string]any{"cursor_num": 200, "cursor_id": uuid.NewString()}, false, map[string]any{"cursor_num": pagination.FirstPageNum(true)}},
		{"received:desc", "WalkBatchesByReceivedDesc", "idx_inventory_batches_tenant_received", "ROW(created_at, id) <", true,
			map[string]any{"cursor_at": day.AddDate(0, 0, -5), "cursor_id": uuid.NewString()}, false, map[string]any{"cursor_at": pagination.FirstPageSortValue()}},
	} {
		// base binds the walk's arguments at their neutral value; a row sets what it asks for.
		base := func(set map[string]any) map[string]any {
			out := map[string]any{"walk_tenant": tid, "product_id": nil, "status": "", "has_stock": false, "maker": "", "number_prefix": "",
				"expiry_from": nil, "expiry_to": nil, "scan_budget": pagination.ScanBudget, "page_size": 51, "has_residual": false,
				"cursor_id": uuid.Max.String()}
			if !s.desc {
				out["cursor_id"] = uuid.Nil.String()
			}
			maps.Copy(out, s.first)
			maps.Copy(out, set)
			return out
		}
		var rows []pgtest.SortGateRow
		// add is one row of the gate: a walk with no residual is held to its page; one that spends the budget proves the seed
		// reaches it, and one that matches proves the walk found something within it.
		add := func(name string, set map[string]any, spends bool) {
			named := base(set)
			r := pgtest.SortGateRow{Name: s.name + "/" + name, Statement: pgtest.ShippedStatement(t, "sql/batch_register.sql", s.statement), Named: named, Tenant: tid,
				Modes: []pgtest.PlanMode{pgtest.Custom}, WantIndexes: []string{s.index}, ScanBudget: pagination.ScanBudget, StepsColumn: "scanned",
				PlanChecks: []func(testing.TB, pgtest.PlanMode, string){func(t testing.TB, _ pgtest.PlanMode, plan string) {
					t.Helper()
					found := false
					pgtest.ParsePlan(t, plan).Walk(func(n pgtest.PlanNode) {
						found = found || (n.IndexName == s.index && strings.Contains(n.IndexCond, s.keyset))
					})
					if !found {
						t.Errorf("%q is in no Index Cond of %s (it would be read as a Filter):\n%s", s.keyset, s.index, plan)
					}
				}}}
			if named["has_residual"] == false {
				r.PageReads = 51
			}
			if spends {
				r.ScanAtLeast = pagination.ScanBudget
			} else {
				r.MinMatched = 1
			}
			rows = append(rows, r)
		}
		filtered := func(set map[string]any) map[string]any {
			set["has_residual"] = true
			return set
		}
		add("as it opens", map[string]any{}, false)
		add("a later page", maps.Clone(s.later), false)
		add("in stock", filtered(map[string]any{"has_stock": true}), false)
		add("one maker", filtered(map[string]any{"maker": "acme"}), false)
		add("quarantined", filtered(map[string]any{"status": "quarantined"}), true)
		add("one medicine", filtered(map[string]any{"product_id": product}), true)
		add("a number that matches nothing", filtered(map[string]any{"number_prefix": "zz-nothing"}), true)
		if s.dates {
			add("an expiry range", map[string]any{"expiry_from": day, "expiry_to": day.AddDate(2, 0, 0)}, false)
		}
		t.Run(s.name, func(t *testing.T) { // arch-test:serial — shares one seeded company
			pgtest.SortGate(t, sharedPG.Pool(), rows)
		})
	}

	ids := make([]string, 51)
	for i := range ids {
		ids[i] = uuid.NewString()
	}
	t.Run("the page's rows by id", func(t *testing.T) { // arch-test:serial — shares one seeded company
		pgtest.SortGate(t, sharedPG.Pool(), []pgtest.SortGateRow{{Name: "by id", Statement: pgtest.ShippedStatement(t, "sql/batch_register.sql", "ListRegisterBatchesByIDs"),
			Named: map[string]any{"tenant_id": tid, "ids": ids}, Tenant: tid, Modes: []pgtest.PlanMode{pgtest.Custom},
			WantIndexes: []string{"uq_batches_id_tenant", "products_pkey"}}})
	})
}
