//go:build integration

// arch-test:no-timeout-needed — per-test clone database; each case is a handful of short
// tenant-scoped statements on a fresh tenant.

package adapters_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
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
)

// numberlessBatch is a batch an import landed without its number, keyed by its source key;
// stocked > 0 takes that many units in (inbound).
func (r *stockRig) numberlessBatch(t *testing.T, productID product.ID, sourceKey string, spec batch.ImportSpec, stocked int64) *batch.Batch {
	t.Helper()
	spec.BatchNumber = ""
	b, err := batch.NewImported(batch.ID(ids.NewV7().String()), productID, r.tid, r.actor, uuid.Nil,
		bulkimport.Origin{ImportID: uuid.New(), SourceKey: sourceKey}, spec, fixedNow)
	require.NoError(t, err)
	if stocked > 0 {
		require.NoError(t, b.ApplyMovement(batch.MovementInbound, stocked, fixedNow, fixedNow))
	}
	require.NoError(t, r.batches.AddMany(r.ctx, r.tid, []*batch.Batch{b}))
	return b
}

// Two numberless batches of one product land side by side (the unique number covers numbered batches
// only); a numbered duplicate still clashes. The batch edit sets the number once, and a number another
// batch of the product has answers ErrBatchNumberTaken.
//
// SQL-contract: uq_batches_product_number (the full index: NULLs are distinct, so it holds only a number that
// is present), InsertBatches' NULLIF, UpdateBatchWithVersionCheck.
func TestBatchRepository_NumberlessBatchesLandAndTakeTheirNumberLater(t *testing.T) {
	t.Parallel()
	rig := newStockRig(t)
	pid := rig.product(t, product.Spec{DosageForm: "Tablet"})
	numbered := rig.importedBatch(t, pid, fullBatchSpec(), 0)
	first := rig.numberlessBatch(t, pid, "1001|||2028-03|250", fullBatchSpec(), 4)
	second := rig.numberlessBatch(t, pid, "1001|||2028-03|260", fullBatchSpec(), 6)

	for _, b := range []*batch.Batch{first, second} {
		got, err := rig.batches.GetByID(rig.ctx, rig.tid, b.ID())
		require.NoError(t, err)
		require.False(t, got.HasBatchNumber())
		require.Equal(t, []string{"batch_number"}, completeness.Fields(got.MissingFields()))
		require.Equal(t, b.QuantityOnHand(), got.QuantityOnHand(), "its stock counts")
	}

	twin, err := batch.NewImported(batch.ID(ids.NewV7().String()), pid, rig.tid, rig.actor, uuid.Nil, testOrigin(), batch.ImportSpec{BatchNumber: numbered.BatchNumber()}, fixedNow)
	require.NoError(t, err)
	require.ErrorIs(t, rig.batches.AddMany(rig.ctx, rig.tid, []*batch.Batch{twin}), batch.ErrBatchNumberTaken)

	fill := command.NewFillBatchHandler(rig.batches, policytest.Default(), func() time.Time { return fixedNow })
	set := func(b *batch.Batch, number string) error {
		return fill.Handle(rig.ctx, command.FillBatchCommand{TenantID: rig.tid, ActorMembershipID: rig.actor, BatchID: b.ID(), Fill: batch.Fill{BatchNumber: &number}})
	}
	require.ErrorIs(t, set(first, numbered.BatchNumber()), batch.ErrBatchNumberTaken)
	require.NoError(t, set(first, "NB-FILLED"))
	got, err := rig.batches.GetByID(rig.ctx, rig.tid, first.ID())
	require.NoError(t, err)
	require.Equal(t, "NB-FILLED", got.BatchNumber())
	require.Empty(t, got.MissingFields())
	require.ErrorIs(t, set(second, "NB-FILLED"), batch.ErrBatchNumberTaken)
}

// Numberless stock is on hand and counted, but never sellable: the product reads it unsellable, FEFO
// never offers it, the incomplete list names it first, the missing filter and the counts find it,
// and a reservation short because of it names the gap.
//
// SQL-contract: the sellable CASEs, ListFefoForProduct, ListIncompleteBatchesForProduct, the
// batch.batch_number filter and CompletenessBatchCounts.
func TestNumberlessStock_CountsButNeverSells(t *testing.T) {
	t.Parallel()
	res := newReservationRig(t)
	pool := repoFixture(t)
	rig := &stockRig{ctx: res.ctx, tid: res.tid, actor: res.actor, products: adapters.NewProductRepository(pool, res.tx), batches: res.batches}
	pid := rig.product(t, product.Spec{DosageForm: "Tablet"})
	noExpiry := rig.importedBatch(t, pid, batch.ImportSpec{}, 3)
	numberless := rig.numberlessBatch(t, pid, "1001|||2028-03|250", fullBatchSpec(), 7)
	w := windowAt(fixedNow, 1)

	reader := adapters.NewProductReader(pool, pg.NewTransactor(pool))
	v, err := reader.GetProduct(rig.ctx, rig.tid, pid, w)
	require.NoError(t, err)
	require.Equal(t, int64(10), v.StockOnHand)
	require.Zero(t, v.StockAvailable)
	require.Equal(t, int64(10), v.StockUnsellable)

	fefo, err := rig.batches.ListFefoForProduct(rig.ctx, rig.tid, pid, w.MinSellable)
	require.NoError(t, err)
	require.Empty(t, fefo)
	incomplete, err := rig.batches.ListIncompleteForProduct(rig.ctx, rig.tid, pid, w.MinSellable)
	require.NoError(t, err)
	require.Len(t, incomplete, 2)
	require.Equal(t, numberless.ID(), incomplete[0].ID(), "a missing number is named first")
	require.Equal(t, noExpiry.ID(), incomplete[1].ID())

	views, err := reader.ListProducts(rig.ctx, rig.tid, query.ProductListFilter{Missing: "batch.batch_number"}, w, pagination.Cursor{}, 50)
	require.NoError(t, err)
	require.Equal(t, []string{pid.String()}, viewIDs(views))
	_, missing := countsByKind(t, adapters.NewCompletenessCounts(pool, pg.NewTransactor(pool)), tenancy.ID(rig.tid))
	require.Equal(t, int64(1), missing[completeness.KindBatch]["batch_number"])

	got, err := res.reserve.Handle(rig.ctx, command.ReserveOrderStockCommand{RequestID: uuid.New(),
		TenantID: rig.tid, OrderID: uuid.NewString(), ActorMembershipID: rig.actor,
		Lines: []command.ReserveLine{{ProductID: pid, Quantity: 5}},
	})
	require.NoError(t, err)
	require.False(t, got.Reserved)
	require.NotNil(t, got.Gap)
	require.Equal(t, completeness.MissingError{Kind: completeness.KindBatch, RecordID: numberless.ID().String(),
		RecordName: "1001|||2028-03|250", Field: "batch_number", Action: completeness.ActionSelling}, *got.Gap)
}

// A hold on a numberless batch (unreachable through a reservation, kept as the rule) never ships and
// never invoices: the shipment answers the gap, and the invoice read names the batch and its field.
//
// SQL-contract: FirstHeldBatchMissingForInvoice.
func TestNumberlessHold_NeverShipsOrInvoices(t *testing.T) {
	t.Parallel()
	res := newReservationRig(t)
	pool := repoFixture(t)
	rig := &stockRig{ctx: res.ctx, tid: res.tid, actor: res.actor, products: adapters.NewProductRepository(pool, res.tx), batches: res.batches}
	pid := rig.product(t, product.Spec{DosageForm: "Tablet"})
	mrp := int64(25000)
	noMRP := rig.importedBatch(t, pid, batch.ImportSpec{ExpiryDate: monthEnd(2028, time.March)}, 10)
	numberless := rig.numberlessBatch(t, pid, "1001|||2028-03|250", batch.ImportSpec{ExpiryDate: monthEnd(2028, time.March), MRPPaise: &mrp}, 10)
	order := uuid.NewString()
	rig.hold(t, noMRP, order, batch.MovementReservation, 2)
	rig.hold(t, numberless, order, batch.MovementReservation, 3)

	movements := adapters.NewStockMovementRepository(pool, pg.NewTransactor(pool))
	gap, ok, err := movements.FirstHeldBatchMissingForInvoice(rig.ctx, rig.tid, order)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, query.HeldGap{Batch: query.BatchRef{ID: numberless.ID().String(), Number: "1001|||2028-03|250"}, Field: "batch_number"}, gap,
		"a missing number is named before a missing MRP")

	err = res.shipper.Handle(rig.ctx, command.ShipOrderForDispatchCommand{
		TenantID: rig.tid, RequestID: uuid.New(), OrderID: uuid.MustParse(order), ConsignmentNoteID: uuid.New(), Actor: rig.actor,
		Expected: []command.ProductQuantity{{ProductID: pid.String(), Quantity: 5}},
	})
	missing, isGap := errors.AsType[*completeness.MissingError](err)
	require.True(t, isGap, "err = %v", err)
	require.Equal(t, "batch_number", missing.Field)
	got, err := rig.batches.GetByID(rig.ctx, rig.tid, numberless.ID())
	require.NoError(t, err)
	require.Equal(t, int64(10), got.QuantityOnHand(), "nothing left")
}
