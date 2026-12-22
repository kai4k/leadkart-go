//go:build integration

// arch-test:no-timeout-needed — every test in this file uses the shared
//   pgtest container (per-package); pgxpool internal conn timeouts +
//   package-level `task ci:test:int -timeout=15m` already bound execution.
//   Per-test context.WithTimeout would be belt-and-suspenders against the
//   shared-pool + parallel-with-RLS canon shape.
//
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.

package adapters_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/inventory/adapters"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
)

// TestKeysetStockMovementsPage_UsesIndexUnderRLS asserts the SHIPPED per-batch ledger read
// (ListMovementsByBatchPage, as internal/inventory/adapters/sql/stock_movements.sql states it) is an index
// read of idx_movements_batch_keyset (batch_id, occurred_at DESC, id DESC) — ADR 0038 + migration
// 20260603000001. Seeds 200 inbound movements through the batch aggregate so the planner has enough rows to
// prefer the index.
func TestKeysetStockMovementsPage_UsesIndexUnderRLS(t *testing.T) {
	pool := repoFixture(t)
	tid := seedTenant(t, pool)
	// the rows, their pages and their statistics go back: the package's other plan gates read these tables
	sharedPG.GiveBack(t,
		pgtest.Rows{Table: "inventory.stock_movements", Where: "tenant_id = $1::uuid", Args: []any{tid.String()}},
		pgtest.Rows{Table: "inventory.batches", Where: "tenant_id = $1::uuid", Args: []any{tid.String()}},
		pgtest.Rows{Table: "inventory.products", Where: "tenant_id = $1::uuid", Args: []any{tid.String()}})
	ctx := tenantCtx(t, tid)
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	tx := pg.NewTransactor(pool)
	products := adapters.NewProductRepository(pool, tx)
	batches := adapters.NewBatchRepository(pool, tx)
	movements := adapters.NewStockMovementRepository(pool, tx)
	actor := membership.ID(ids.NewV7().String())

	p, err := product.New(product.ID(ids.NewV7().String()), tid, actor,
		product.Spec{SKU: "MOV-EXPL", Name: "MovExpl", DosageForm: "Tablet",
			PackSize: "10", HSNCode: "3004", GSTRateBps: 500}, fixedNow)
	if err != nil {
		t.Fatalf("product.New: %v", err)
	}
	if err := products.Add(ctx, p); err != nil {
		t.Fatalf("Add product: %v", err)
	}

	b, err := batch.New(batch.ID(ids.NewV7().String()), p.ID(), tid, actor,
		batch.Spec{
			BatchNumber:                "LOT-MOV",
			ManufactureDate:            time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
			ExpiryDate:                 time.Date(2028, 1, 31, 0, 0, 0, 0, time.UTC),
			ManufacturerName:           "Acme",
			ManufacturingLicenceNumber: "ML-1",
			MRPPaise:                   100,
			PurchasePricePaise:         50,
		}, fixedNow)
	if err != nil {
		t.Fatalf("batch.New: %v", err)
	}
	if err := batches.Add(ctx, b); err != nil {
		t.Fatalf("Add batch: %v", err)
	}

	const seedCount = 200
	for i := range seedCount {
		// Distinct occurred_at per row keeps the keyset index discriminating.
		occurredAt := fixedNow.Add(time.Duration(i) * time.Second)
		err := tx.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
			// Reload + apply under one tx: version check and outbox write stay consistent.
			return batches.UpdateByID(ctx, tid, b.ID(), func(bb *batch.Batch) (bool, error) {
				if err := bb.ApplyMovement(batch.MovementInbound, 1, occurredAt, occurredAt); err != nil {
					return false, err
				}
				m, err := stockmovement.New(
					stockmovement.ID(ids.NewV7().String()),
					stockmovement.Spec{
						BatchID:             b.ID(),
						ProductID:           p.ID(),
						TenantID:            tid,
						Type:                batch.MovementInbound,
						Quantity:            1,
						QuantityOnHandAfter: bb.QuantityOnHand(),
						Reason:              fmt.Sprintf("seed-%d", i),
						ActorMembershipID:   actor,
					}, occurredAt)
				if err != nil {
					return false, err
				}
				if err := movements.Add(ctx, m); err != nil {
					return false, err
				}
				return true, nil
			})
		})
		if err != nil {
			t.Fatalf("seed movement %d: %v", i, err)
		}
	}

	// as the owner: the application role does not own the table, and PostgreSQL skips its ANALYZE with
	// only a warning, which left the plan to whatever statistics an earlier test had left behind
	sharedPG.Analyze(t, "inventory.stock_movements")

	st := pgtest.ShippedStatement(t, "sql/stock_movements.sql", "ListMovementsByBatchPage")
	// the repository's own first-page bound (the cursor is empty, so the repo sends the sentinels)
	args := st.Args(t, []any{b.ID().String()}, map[string]any{
		"type":               "",
		"cursor_occurred_at": pgconv.PgRequiredTimestamp(pagination.FirstPageSortValue()),
		"cursor_id":          pgconv.PgUUID(uuid.Max),
		"limit":              51,
	})
	for mode, plan := range st.PlanBoth(t, pool, tid.String(), args...) {
		require.NotContains(t, plan, `"Node Type": "Seq Scan"`, "%s plan scans the whole table:\n%s", mode, plan)
		require.Contains(t, plan, "idx_movements_batch_keyset", "%s plan does not use the per-batch keyset index:\n%s", mode, plan)
	}
}
