//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; the companies are seeded by bulk statements as the schema owner,
// on t.Context().
// arch-test:raw-sql-justified — seeds 30,000 movements, their medicines and batches and a tail of 5,000 small companies in
// bulk statements as the schema owner (foreign keys off: the plan, not the stock graph, is under test) for realistic statistics.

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

// The movement register (ADR 0089) reads each seek and direction as a walk of an ordered (occurred_at, id) index under the
// list scan budget, never a Sort. The gated company holds a catalogue of 5,000 medicines, 15,000 movements of 500 of them and 1,500 batches (one in a
// hundred a write-off), beside four companies of 3,750 and a tail of 5,000 companies of one movement each.
func TestMovementRegister_UsesItsIndexPerSeek(t *testing.T) {
	const seed = "mvr"
	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	tail := pgtest.Tail{Seed: seed, From: 5, To: 5004, Each: 1, Like: pgtest.Company(seed, 0)}
	companies := pgtest.Rows{Where: `tenant_id IN (SELECT md5($1::text || g)::uuid FROM generate_series(0, 4) g)`, Args: []any{seed}}
	movementRows, batchRows, productRows := companies, companies, companies
	movementRows.Table, batchRows.Table, productRows.Table = "inventory.stock_movements", "inventory.batches", "inventory.products"
	sharedPG.GiveBack(t, movementRows, batchRows, productRows, tail.Rows("inventory.stock_movements"))
	for _, stmt := range []string{
		`SET session_replication_role = replica`,
		`INSERT INTO inventory.products (id, tenant_id, sku, name, dosage_form, pack_size, hsn_code, gst_rate_bps, created_at, updated_at, created_by_membership_id)
		   SELECT md5($1::text || 'p' || c || '-' || g)::uuid, md5($1::text || c)::uuid, 'SKU-' || c || '-' || g, 'Product ' || g, 'Tablet', '10x10', '3004', 500,
		          now(), now(), gen_random_uuid()
		   FROM generate_series(0, 4) c CROSS JOIN generate_series(0, 499) g`,
		// the gated company's catalogue is far larger than a page: at 500 medicines, hashing them all costs about what a
		// page's primary key probes do, and the by-id plan would follow whatever statistics the shared tables were left with
		`INSERT INTO inventory.products (id, tenant_id, sku, name, dosage_form, pack_size, hsn_code, gst_rate_bps, created_at, updated_at, created_by_membership_id)
		   SELECT md5($1::text || 'p0-' || g)::uuid, md5($1::text || 0)::uuid, 'SKU-0-' || g, 'Product ' || g, 'Tablet', '10x10', '3004', 500,
		          now(), now(), gen_random_uuid()
		   FROM generate_series(500, 4999) g`,
		`INSERT INTO inventory.batches (id, product_id, tenant_id, batch_number, manufacturer_name, manufacturing_licence_number,
		        mrp_paise, purchase_price_paise, quantity_on_hand, created_at, updated_at, created_by_membership_id)
		   SELECT md5($1::text || 'b' || c || '-' || g)::uuid, md5($1::text || 'p' || c || '-' || (g % 500))::uuid, md5($1::text || c)::uuid,
		          'LOT-' || g, 'Acme', 'ML-1', 1000, 500, 10, now(), now(), gen_random_uuid()
		   FROM generate_series(0, 4) c CROSS JOIN generate_series(0, 1499) g`,
		// movement g of the gated company when g < 15,000 (one in 25 of one busy batch), else of one of the four others
		`INSERT INTO inventory.stock_movements (id, batch_id, product_id, tenant_id, type, quantity, quantity_on_hand_after, reason, actor_membership_id, occurred_at)
		   SELECT md5($1::text || 'm' || g)::uuid,
		          md5($1::text || 'b' || c || '-' || CASE WHEN g < 15000 AND g % 25 = 0 THEN 17 ELSE g % 1500 END)::uuid,
		          md5($1::text || 'p' || c || '-' || (CASE WHEN g < 15000 AND g % 25 = 0 THEN 17 ELSE g % 1500 END % 500))::uuid,
		          md5($1::text || c)::uuid,
		          CASE WHEN g % 100 = 3 THEN 'write_off' WHEN g % 2 = 0 THEN 'inbound' ELSE 'outbound' END,
		          1, 5, 'seed', gen_random_uuid(), now() - (g || ' minutes')::interval
		   FROM (SELECT g, CASE WHEN g < 15000 THEN 0 ELSE 1 + g % 4 END AS c FROM generate_series(0, 29999) g) s`,
		`ANALYZE inventory.products`,
		`ANALYZE inventory.batches`,
		`ANALYZE inventory.stock_movements`,
	} {
		var args []any
		if strings.Contains(stmt, "$1") {
			args = []any{seed}
		}
		_, err := owner.Exec(ctx, stmt, args...)
		require.NoError(t, err, stmt)
	}
	pgtest.Seeded(t, owner, "inventory.products") // the seed above analysed them
	pgtest.Seeded(t, owner, "inventory.batches")
	pgtest.SeedTail(t, owner, tail, "inventory.stock_movements") // and analysed

	tid := pgtest.Company(seed, 0)
	var product, batchID string
	require.NoError(t, owner.QueryRow(ctx, `SELECT md5($1::text || 'p0-17')::uuid::text, md5($1::text || 'b0-17')::uuid::text`, seed).Scan(&product, &batchID))
	now := time.Now().UTC()

	for _, s := range []struct {
		name, statement, index string
		desc                   bool
		types                  []string
		set                    map[string]any
		page                   int // the page asked for
	}{
		{"company newest", "WalkMovementsDesc", "idx_movements_tenant_occurred", true, []string{}, nil, 51},
		{"company oldest", "WalkMovementsAsc", "idx_movements_tenant_occurred", false, []string{}, nil, 51},
		{"type newest", "WalkMovementsOfTypeDesc", "idx_inventory_stock_movements_tenant_type", true, []string{"write_off"}, nil, 51},
		{"type oldest", "WalkMovementsOfTypeAsc", "idx_inventory_stock_movements_tenant_type", false, []string{"inbound"}, nil, 51},
		{"medicine newest", "WalkMovementsOfProductDesc", "idx_movements_product_keyset", true, []string{}, map[string]any{"product_id": product}, 51},
		{"medicine oldest", "WalkMovementsOfProductAsc", "idx_movements_product_keyset", false, []string{}, map[string]any{"product_id": product}, 51},
		{"batch newest", "WalkMovementsOfBatchDesc", "idx_movements_batch_keyset", true, []string{}, map[string]any{"batch_id": batchID}, 51},
		{"batch oldest", "WalkMovementsOfBatchAsc", "idx_movements_batch_keyset", false, []string{}, map[string]any{"batch_id": batchID}, 51},
	} {
		keyset := "ROW(occurred_at, id) <"
		cursorAt, cursorID, later := pagination.FirstPageSortValue(), uuid.Max, now.AddDate(0, 0, -5)
		if !s.desc {
			keyset, cursorAt, cursorID, later = "ROW(occurred_at, id) >", time.Time{}, uuid.Nil, now.AddDate(0, 0, -8)
		}
		base := func(set map[string]any) map[string]any {
			out := map[string]any{"walk_tenant": tid, "product_id": nil, "batch_id": nil, "types": s.types, "occurred_from": nil, "occurred_before": nil,
				"scan_budget": pagination.ScanBudget, "page_size": s.page, "has_residual": false, "cursor_at": cursorAt, "cursor_id": cursorID.String()}
			maps.Copy(out, s.set)
			maps.Copy(out, set)
			return out
		}
		var rows []pgtest.SortGateRow
		add := func(name string, set map[string]any) {
			named := base(set)
			rows = append(rows, pgtest.SortGateRow{Name: s.name + "/" + name, Statement: pgtest.ShippedStatement(t, "sql/movement_register.sql", s.statement),
				Named: named, Tenant: tid, Modes: []pgtest.PlanMode{pgtest.Custom}, WantIndexes: []string{s.index}, ScanBudget: pagination.ScanBudget,
				StepsColumn: "scanned", PageReads: s.page, MinMatched: 1,
				PlanChecks: []func(testing.TB, pgtest.PlanMode, string){func(t testing.TB, _ pgtest.PlanMode, plan string) {
					t.Helper()
					found := false
					pgtest.ParsePlan(t, plan).Walk(func(n pgtest.PlanNode) {
						found = found || (n.IndexName == s.index && strings.Contains(n.IndexCond, keyset))
					})
					if !found {
						t.Errorf("%q is in no Index Cond of %s (it would be read as a Filter):\n%s", keyset, s.index, plan)
					}
				}}})
		}
		add("as it opens", nil)
		add("a later page", map[string]any{"cursor_at": later, "cursor_id": uuid.NewString()})
		add("a range of days", map[string]any{"occurred_from": now.AddDate(0, 0, -9), "occurred_before": now.AddDate(0, 0, -2)})
		t.Run(s.name, func(t *testing.T) { // arch-test:serial — shares one seeded company
			pgtest.SortGate(t, sharedPG.Pool(), rows)
		})
	}

	// A residual no movement matches spends the budget and no more.
	t.Run("a type the medicine never moved", func(t *testing.T) { // arch-test:serial — shares one seeded company
		pgtest.SortGate(t, sharedPG.Pool(), []pgtest.SortGateRow{{Name: "residual", Statement: pgtest.ShippedStatement(t, "sql/movement_register.sql", "WalkMovementsDesc"),
			Named: map[string]any{"walk_tenant": tid, "product_id": nil, "batch_id": nil, "types": []string{"release", "quarantine"}, "occurred_from": nil,
				"occurred_before": nil, "scan_budget": pagination.ScanBudget, "page_size": 51, "has_residual": true,
				"cursor_at": pagination.FirstPageSortValue(), "cursor_id": uuid.Max.String()},
			Tenant: tid, Modes: []pgtest.PlanMode{pgtest.Custom}, WantIndexes: []string{"idx_movements_tenant_occurred"},
			ScanBudget: pagination.ScanBudget, StepsColumn: "scanned", ScanAtLeast: pagination.ScanBudget}})
	})

	ids := make([]string, 51)
	for i := range ids {
		ids[i] = uuid.NewString()
	}
	t.Run("the page's rows by id", func(t *testing.T) { // arch-test:serial — shares one seeded company
		pgtest.SortGate(t, sharedPG.Pool(), []pgtest.SortGateRow{{Name: "by id", Statement: pgtest.ShippedStatement(t, "sql/movement_register.sql", "ListRegisterMovementsByIDs"),
			Named: map[string]any{"tenant_id": tid, "ids": ids}, Tenant: tid, Modes: []pgtest.PlanMode{pgtest.Custom},
			WantIndexes: []string{"products_pkey", "stock_movements_pkey", "uq_batches_id_tenant"}}})
	})
}
