//go:build integration

// arch-test:no-timeout-needed — per-test clone database; each case is a handful of short
// tenant-scoped statements on a fresh tenant.

package adapters_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/homefacts"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/adapters"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/app/policytest"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockchange"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
)

// A fractional opening stock lands as the gap opening_stock (review I-1): the value as imported is
// stored, the product list's batch.opening_stock filter and the counts find it, and the next stock
// movement on the batch clears it, through the one-batch write (a logged movement) and the many-batch
// write (UpdateByIDs) alike.
//
// SQL-contract: InsertBatches, GetBatchByID, UpdateBatchWithVersionCheck and UpdateBatchesMany carry
// opening_stock_pending; the batch.opening_stock filter; CompletenessBatchCounts.
func TestOpeningStockGap_LandsCountsAndClearsOnAMovement(t *testing.T) {
	t.Parallel()
	rig := newStockRig(t)
	pool := repoFixture(t)
	pid := rig.product(t, product.Spec{DosageForm: "Tablet"})
	spec := fullBatchSpec()
	spec.OpeningStockPending = "196.9"
	logged := rig.importedBatch(t, pid, spec, 0)
	spec.OpeningStockPending = "2.5"
	many := rig.importedBatch(t, pid, spec, 0)

	got, err := rig.batches.GetByID(rig.ctx, rig.tid, logged.ID())
	require.NoError(t, err)
	require.Equal(t, "196.9", got.OpeningStockPending())
	require.Equal(t, []string{"opening_stock"}, completeness.Fields(got.MissingFields()))
	require.Zero(t, got.QuantityOnHand(), "never rounded")

	w := windowAt(fixedNow, 1)
	reader := adapters.NewProductReader(pool, pg.NewTransactor(pool))
	views, err := reader.ListProducts(rig.ctx, rig.tid, query.ProductListFilter{Missing: "batch.opening_stock"}, w, pagination.Cursor{}, 50)
	require.NoError(t, err)
	require.Equal(t, []string{pid.String()}, viewIDs(views))
	counter := adapters.NewCompletenessCounts(pool, pg.NewTransactor(pool))
	totals, missing := countsByKind(t, counter, tenancy.ID(rig.tid))
	require.Equal(t, int64(1), missing[completeness.KindBatch]["opening_stock"], "per product")
	require.Equal(t, int64(2), totals[completeness.KindBatch].Incomplete, "per batch")

	rig.logged(t, pool, command.LogStockMovementCommand{TenantID: rig.tid, BatchID: logged.ID(), ActorMembershipID: rig.actor,
		Type: batch.MovementInbound, Quantity: 196, Reason: "opening stock counted"})
	got, err = rig.batches.GetByID(rig.ctx, rig.tid, logged.ID())
	require.NoError(t, err)
	require.Empty(t, got.OpeningStockPending())
	require.Equal(t, int64(196), got.QuantityOnHand())

	require.NoError(t, rig.batches.UpdateByIDs(rig.ctx, rig.tid, []batch.ID{many.ID()}, func(b *batch.Batch) (bool, error) {
		return true, b.ApplyMovement(batch.MovementInbound, 2, fixedNow, fixedNow)
	}))
	got, err = rig.batches.GetByID(rig.ctx, rig.tid, many.ID())
	require.NoError(t, err)
	require.Empty(t, got.OpeningStockPending())

	views, err = reader.ListProducts(rig.ctx, rig.tid, query.ProductListFilter{Missing: "batch.opening_stock"}, w, pagination.Cursor{}, 50)
	require.NoError(t, err)
	require.Empty(t, views)
	_, missing = countsByKind(t, counter, tenancy.ID(rig.tid))
	require.Zero(t, missing[completeness.KindBatch]["opening_stock"])
}

// A numberless batch never sets the MRP a quote is held to (review I-2): it cannot ship, so its lower
// printed MRP is not the cap, and the product is not "MRP missing" for it.
//
// SQL-contract: ListProductPrices' batch_number IS NOT NULL.
func TestProductPrices_ANumberlessBatchNeverSetsTheCap(t *testing.T) {
	t.Parallel()
	rig := newStockRig(t)
	pool := repoFixture(t)
	pid := rig.product(t, product.Spec{DosageForm: "Tablet", DefaultSaleRatePaise: 25000})
	rig.batchAt(t, pid, monthEnd(2028, time.March), 30000, 10, 0, 0)
	low := fullBatchSpec()
	mrp := int64(20000)
	low.MRPPaise = &mrp
	rig.numberlessBatch(t, pid, "1001|||2028-03|200", low, 10)
	noMRP := fullBatchSpec()
	noMRP.MRPPaise = nil
	only := rig.product(t, product.Spec{DosageForm: "Tablet", DefaultSaleRatePaise: 25000})
	rig.numberlessBatch(t, only, "1002|||2028-03|", noMRP, 10)

	got, err := adapters.NewProductReader(pool, pg.NewTransactor(pool)).ProductPrices(rig.ctx, rig.tid, []string{pid.String(), only.String()}, windowAt(fixedNow, 1).MinSellable)
	require.NoError(t, err)
	byID := map[string]query.ProductPrice{}
	for _, p := range got {
		byID[p.ProductID] = p
	}
	require.Equal(t, int64(30000), byID[pid.String()].MrpPaise, "the numbered batch's ₹300, not the numberless ₹200")
	require.False(t, byID[pid.String()].MRPMissing)
	require.Zero(t, byID[only.String()].MrpPaise, "nothing that can ship")
	require.False(t, byID[only.String()].MRPMissing, "a numberless batch without an MRP is not the product's MRP gap")
}

// MARG's "no batch" row whose maker lands in a later chunk is relinked by the many-batch write (review
// I-2): the batch keeps no number (NULL, never ”), and the link sets the supplier.
//
// SQL-contract: UpdateBatchesMany's NULLIF(batch_number, ”).
func TestMakerRelink_KeepsANumberlessBatchNumberless(t *testing.T) {
	t.Parallel()
	rig := newStockRig(t)
	pid := rig.product(t, product.Spec{DosageForm: "Tablet"})
	waiting := rig.numberlessBatch(t, pid, "1001|||2028-03|250", batch.ImportSpec{PendingMakerKey: "SUP-NB"}, 5)

	maker := batch.MakerFacts{Link: batch.MakerLanded, SupplierID: makerSupplierUUID, Name: "Acme Labs", MfgLicence: "ML-9"}
	require.NoError(t, rig.batches.UpdateByIDs(rig.ctx, rig.tid, []batch.ID{waiting.ID()}, func(b *batch.Batch) (bool, error) {
		return b.LinkMaker("SUP-NB", maker, rig.actor, fixedNow)
	}))
	got, err := rig.batches.GetByID(rig.ctx, rig.tid, waiting.ID())
	require.NoError(t, err)
	require.False(t, got.HasBatchNumber())
	require.Equal(t, makerSupplierUUID, got.SupplierID())
	require.Empty(t, got.PendingMakerKey())
}

// Numberless stock is not sellable stock anywhere a product's stock is summed (review I-2): the
// product list splits it unsellable, and a product holding only numberless units is below its reorder
// level in the reorder scan and on the Home.
//
// SQL-contract: ListProductStockPage's sellable CASEs, ListProductsBelowReorderForTenant, HomeStockLow.
func TestNumberlessStock_IsNeverSellableStock(t *testing.T) {
	t.Parallel()
	rig := newStockRig(t)
	pool := repoFixture(t)
	pid := rig.product(t, product.Spec{DosageForm: "Tablet", ReorderLevel: 10})
	rig.numberlessBatch(t, pid, "1001|||2028-03|250", fullBatchSpec(), 50)
	w := windowAt(fixedNow, 1)

	views, err := adapters.NewProductReader(pool, pg.NewTransactor(pool)).ListProducts(rig.ctx, rig.tid, query.ProductListFilter{}, w, pagination.Cursor{}, 50)
	require.NoError(t, err)
	require.Len(t, views, 1)
	require.Equal(t, int64(50), views[0].StockOnHand)
	require.Zero(t, views[0].StockAvailable)
	require.Equal(t, int64(50), views[0].StockUnsellable)

	scan := adapters.NewAlertScanRepository(pool, pg.NewTransactor(pool))
	low, err := scan.ListProductsBelowReorder(rig.ctx, uuid.MustParse(rig.tid.String()), w.MinSellable)
	require.NoError(t, err)
	require.Len(t, low, 1)
	require.Equal(t, pid.String(), low[0].ProductID.String())
	require.Zero(t, low[0].StockOnHand, "its 50 units are not sellable")

	alerts, err := adapters.NewHomeFacts(pool, pg.NewTransactor(pool)).StockAlerts(rig.ctx, tenancy.ID(rig.tid), fixedNow, 3)
	require.NoError(t, err)
	require.Equal(t, int64(1), alerts.Totals[homefacts.AlertLowStock])
	for _, a := range alerts.Items {
		if a.Kind == homefacts.AlertLowStock {
			require.Equal(t, pid.String(), a.ProductID)
			require.Zero(t, a.Quantity)
		}
	}
}

// Every read that names a batch names a numberless one by its source key, as Batch.Name does (review
// M-1): the expiry scan (its alert events), the Home's expiring and held rows, and the product ledger.
//
// SQL-contract: ListBatchesForExpiryScan, HomeStockExpiry, HomeStockHeld, ListMovementsByProductPage.
func TestNumberlessBatch_IsNamedByItsSourceKeyWhereABatchIsNamed(t *testing.T) {
	t.Parallel()
	rig := newStockRig(t)
	pool := repoFixture(t)
	pid := rig.product(t, product.Spec{DosageForm: "Tablet", ExpiryAlertThresholdDays: 90})
	const key = "1001|||2026-07|250"
	soon := fullBatchSpec()
	soon.ExpiryDate = monthEnd(2026, time.July)
	b := rig.numberlessBatch(t, pid, key, soon, 0)
	for _, m := range []struct {
		typ batch.MovementType
		qty int64
	}{{batch.MovementInbound, 9}, {batch.MovementQuarantine, 2}} {
		rig.logged(t, pool, command.LogStockMovementCommand{TenantID: rig.tid, BatchID: b.ID(), ActorMembershipID: rig.actor,
			Type: m.typ, Quantity: m.qty, Reason: "count"})
	}

	scan := adapters.NewAlertScanRepository(pool, pg.NewTransactor(pool))
	candidates, err := scan.ListBatchesForExpiryScan(rig.ctx, uuid.MustParse(rig.tid.String()))
	require.NoError(t, err)
	require.Len(t, candidates, 1)
	require.Equal(t, key, candidates[0].BatchNumber)

	alerts, err := adapters.NewHomeFacts(pool, pg.NewTransactor(pool)).StockAlerts(rig.ctx, tenancy.ID(rig.tid), fixedNow, 3)
	require.NoError(t, err)
	named := map[string]string{}
	for _, a := range alerts.Items {
		named[a.Kind] = a.BatchNumber
	}
	require.Equal(t, key, named[homefacts.AlertBatchExpiring])
	require.Equal(t, key, named[homefacts.AlertBatchHeld])

	ledger, err := adapters.NewProductMovementReader(pool, pg.NewTransactor(pool)).ListProductMovements(rig.ctx, rig.tid, pid, "", pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.NotEmpty(t, ledger)
	for _, m := range ledger {
		require.Equal(t, key, m.BatchNumber)
	}
}

// logged moves stock as POST .../movements does, or, for stock in and out, as an approved request does.
func (r *stockRig) logged(t *testing.T, pool *pgxpool.Pool, cmd command.LogStockMovementCommand) {
	t.Helper()
	tx := pg.NewTransactor(pool)
	movements := adapters.NewStockMovementRepository(pool, tx)
	now := func() time.Time { return fixedNow }
	newMovementID := func() stockmovement.ID { return stockmovement.ID(ids.NewV7().String()) }
	if cmd.Type != batch.MovementInbound && cmd.Type != batch.MovementOutbound {
		_, err := command.NewLogStockMovementHandler(tx, r.batches, movements, policytest.Default(), now, newMovementID).Handle(r.ctx, cmd)
		require.NoError(t, err)
		return
	}
	changes := adapters.NewStockChangeRepository(pool, tx)
	id, err := command.NewRequestStockChangeHandler(r.batches, changes, now, func() stockchange.ID { return stockchange.ID(ids.NewV7().String()) }).
		Handle(r.ctx, command.RequestStockChangeCommand{TenantID: cmd.TenantID, ActorID: cmd.ActorMembershipID, BatchID: cmd.BatchID,
			Type: cmd.Type, Quantity: cmd.Quantity, Reason: cmd.Reason})
	require.NoError(t, err)
	require.NoError(t, command.NewDecideStockChangeHandler(tx, changes, r.batches, movements, policytest.Default(), now, newMovementID).
		Handle(r.ctx, command.DecideStockChangeCommand{Decision: command.ApproveStockChange, TenantID: cmd.TenantID, ActorID: newMember(), ID: id}))
}
