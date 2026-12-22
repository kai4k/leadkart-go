//go:build integration

// arch-test:no-timeout-needed — per-test clone database; each case is a handful of short
// tenant-scoped statements on a fresh tenant.

package adapters_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/inventory/adapters"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/app/policytest"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
)

// importedProduct is a product an import created with only its SKU and name, by LeadKart staff
// inside operator scope (no membership of the company, ADR 0080).
func (r *stockRig) importedProduct(t *testing.T, spec product.ImportSpec) *product.Product {
	t.Helper()
	spec.SKU = "IMP-" + ids.NewV7().String()[24:]
	if spec.Name == "" {
		spec.Name = "Imported Drug"
	}
	p, err := product.NewImported(product.ID(ids.NewV7().String()), r.tid, "", uuid.New(), testOrigin(), spec, fixedNow)
	require.NoError(t, err)
	return p
}

// importedBatch is a batch an import created; stocked > 0 takes that many units in (inbound).
func (r *stockRig) importedBatch(t *testing.T, productID product.ID, spec batch.ImportSpec, stocked int64) *batch.Batch {
	t.Helper()
	spec.BatchNumber = "NB-" + ids.NewV7().String()[24:]
	b, err := batch.NewImported(batch.ID(ids.NewV7().String()), productID, r.tid, r.actor, uuid.Nil, testOrigin(), spec, fixedNow)
	require.NoError(t, err)
	require.NoError(t, r.batches.AddMany(r.ctx, r.tid, []*batch.Batch{b}))
	if stocked > 0 {
		require.NoError(t, r.batches.UpdateByID(r.ctx, r.tid, b.ID(), func(b *batch.Batch) (bool, error) {
			return true, b.ApplyMovement(batch.MovementInbound, stocked, fixedNow, fixedNow)
		}))
	}
	return b
}

func TestProductRepository_ImportedProductRoundTrips(t *testing.T) {
	t.Parallel()
	rig := newStockRig(t)
	bare := rig.importedProduct(t, product.ImportSpec{})
	yes := true
	full := rig.importedProduct(t, product.ImportSpec{DosageForm: "Tablet", PackSize: "10 x 10", HSNCode: "3004", OwnBrand: &yes, Active: true})
	require.NoError(t, rig.products.AddMany(rig.ctx, rig.tid, []*product.Product{bare, full}))

	got, err := rig.products.GetByID(rig.ctx, rig.tid, bare.ID())
	require.NoError(t, err)
	require.Equal(t, completeness.Fields(bare.MissingFields(true)), completeness.Fields(got.MissingFields(true)))
	require.Equal(t, []string{"dosage_form", "pack_size", "hsn_code", "gst_rate", "drug_schedule"}, completeness.Fields(got.MissingFields(true)))
	_, hasRate := got.GSTRateBps()
	require.False(t, hasRate)
	require.Nil(t, got.OwnBrand(), "own_brand is NULL when the source does not say")
	require.True(t, got.CreatedBy().IsZero())
	require.Equal(t, bare.OperatorPersonID(), got.OperatorPersonID(), "staff imported it: the person, no membership")

	gotFull, err := rig.products.GetByID(rig.ctx, rig.tid, full.ID())
	require.NoError(t, err)
	require.Equal(t, []string{"gst_rate"}, completeness.Fields(gotFull.MissingFields(false)))
	require.NotNil(t, gotFull.OwnBrand())
	require.True(t, *gotFull.OwnBrand())
	require.True(t, gotFull.IsActive())

	// One statement: a SKU the company already has refuses the whole chunk.
	again := rig.importedProduct(t, product.ImportSpec{})
	dup := rig.importedProduct(t, product.ImportSpec{})
	dupSKU, err := product.NewImported(dup.ID(), rig.tid, "", uuid.New(), testOrigin(), product.ImportSpec{SKU: bare.SKU(), Name: "Twin"}, fixedNow)
	require.NoError(t, err)
	require.ErrorIs(t, rig.products.AddMany(rig.ctx, rig.tid, []*product.Product{again, dupSKU}), product.ErrSKUTaken)
	_, err = rig.products.GetByID(rig.ctx, rig.tid, again.ID())
	require.ErrorIs(t, err, product.ErrNotFound, "nothing of the refused chunk was written")

	// A fill persists through the update path; the gap is gone.
	require.NoError(t, rig.products.UpdateByID(rig.ctx, rig.tid, bare.ID(), func(p *product.Product) (bool, error) {
		hsn := "3004"
		return true, p.Fill(rig.actor, product.Fill{HSNCode: &hsn}, fixedNow)
	}))
	filled, err := rig.products.GetByID(rig.ctx, rig.tid, bare.ID())
	require.NoError(t, err)
	require.Equal(t, "3004", filled.HSNCode())

	// Orders' price read keeps a missing rate apart from a 0% rate.
	prices, err := adapters.NewProductReader(repoFixture(t), pg.NewTransactor(repoFixture(t))).
		ProductPrices(rig.ctx, rig.tid, []string{bare.ID().String()}, fixedNow)
	require.NoError(t, err)
	require.Len(t, prices, 1)
	require.False(t, prices[0].GSTRateSet)
}

func TestBatchRepository_ImportedBatchRoundTrips(t *testing.T) {
	t.Parallel()
	rig := newStockRig(t)
	pid := rig.product(t, product.Spec{DosageForm: "Tablet"})
	supplier := uuid.NewString()
	bare := rig.importedBatch(t, pid, batch.ImportSpec{SupplierID: supplier}, 0)

	got, err := rig.batches.GetByID(rig.ctx, rig.tid, bare.ID())
	require.NoError(t, err)
	require.Equal(t, completeness.Fields(bare.MissingFields()), completeness.Fields(got.MissingFields()))
	require.Equal(t, []string{"expiry_date", "mrp", "purchase_price", "manufacturer_name", "manufacturing_licence_number"}, completeness.Fields(got.MissingFields()))
	require.Equal(t, supplier, got.SupplierID())
	require.False(t, got.HasExpiry())
	require.True(t, got.ManufactureDate().IsZero())
	_, hasMRP := got.MRPPaise()
	require.False(t, hasMRP)
	require.Equal(t, rig.actor, got.CreatedBy(), "a member imported it")

	mrp, cost := int64(25000), int64(18000)
	full := rig.importedBatch(t, pid, batch.ImportSpec{
		ExpiryDate: monthEnd(2028, time.March), ManufactureDate: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		ManufacturerName: "Acme", ManufacturingLicenceNumber: "ML-1", MRPPaise: &mrp, PurchasePricePaise: &cost,
	}, 0)
	gotFull, err := rig.batches.GetByID(rig.ctx, rig.tid, full.ID())
	require.NoError(t, err)
	require.Empty(t, gotFull.MissingFields())
	require.True(t, gotFull.ExpiryDate().Equal(monthEnd(2028, time.March)))
	require.Empty(t, gotFull.SupplierID())

	// A batch number the product already has refuses the chunk.
	twin, err := batch.NewImported(batch.ID(ids.NewV7().String()), pid, rig.tid, rig.actor, uuid.Nil, testOrigin(), batch.ImportSpec{BatchNumber: bare.BatchNumber()}, fixedNow)
	require.NoError(t, err)
	require.ErrorIs(t, rig.batches.AddMany(rig.ctx, rig.tid, []*batch.Batch{twin}), batch.ErrBatchNumberTaken)

	// The fill persists: the batch may now sell.
	exp := monthEnd(2029, time.May)
	require.NoError(t, command.NewFillBatchHandler(rig.batches, policytest.Default(), func() time.Time { return fixedNow }).Handle(rig.ctx, command.FillBatchCommand{
		TenantID: rig.tid, ActorMembershipID: rig.actor, BatchID: bare.ID(), Fill: batch.Fill{ExpiryDate: &exp, MRPPaise: &mrp},
	}))
	filled, err := rig.batches.GetByID(rig.ctx, rig.tid, bare.ID())
	require.NoError(t, err)
	require.True(t, filled.ExpiryDate().Equal(exp))
	require.Equal(t, []string{"purchase_price", "manufacturer_name", "manufacturing_licence_number"}, completeness.Fields(filled.MissingFields()))
}

func TestListProducts_MissingFilter(t *testing.T) {
	t.Parallel()
	rig := newStockRig(t)
	reader := adapters.NewProductReader(repoFixture(t), pg.NewTransactor(repoFixture(t)))
	w := windowAt(fixedNow, 1)

	noHSN := rig.importedProduct(t, product.ImportSpec{Active: true})
	require.NoError(t, rig.products.AddMany(rig.ctx, rig.tid, []*product.Product{noHSN}))
	withBatchGap := rig.product(t, product.Spec{DosageForm: "Tablet"})
	rig.batch(t, withBatchGap, monthEnd(2027, time.June), 10, 0, 0)
	rig.importedBatch(t, withBatchGap, batch.ImportSpec{}, 5)
	complete := rig.product(t, product.Spec{DosageForm: "Tablet"})
	rig.batch(t, complete, monthEnd(2027, time.June), 10, 0, 0)

	list := func(missing string) []string {
		t.Helper()
		views, err := reader.ListProducts(rig.ctx, rig.tid, query.ProductListFilter{Missing: missing}, w, pagination.Cursor{}, 50)
		require.NoError(t, err)
		return viewIDs(views)
	}
	require.Equal(t, []string{noHSN.ID().String()}, list("hsn_code"))
	require.Equal(t, []string{noHSN.ID().String()}, list("gst_rate"))
	require.Equal(t, []string{withBatchGap.String()}, list("batch.expiry_date"))
	require.Equal(t, []string{withBatchGap.String()}, list("batch.mrp"))
	require.ElementsMatch(t, []string{noHSN.ID().String(), withBatchGap.String(), complete.String()}, list(""))

	// The imported batch's free units are unsellable: FEFO never offers them.
	v, err := reader.GetProduct(rig.ctx, rig.tid, withBatchGap, w)
	require.NoError(t, err)
	require.Equal(t, int64(10), v.StockAvailable)
	require.Equal(t, int64(5), v.StockUnsellable)
	require.Equal(t, v.StockOnHand, v.StockReserved+v.StockAvailable+v.StockUnsellable+v.StockQuarantined)
	gap, err := reader.GetProduct(rig.ctx, rig.tid, noHSN.ID(), w)
	require.NoError(t, err)
	require.Nil(t, gap.GSTRateBps)
}

// FEFO offers only what a reservation may take and the invoice will accept: never a batch
// without an expiry (it cannot be sold) or without an MRP (the invoice refuses it, preflight M12).
func TestFEFO_SkipsBatchesWithoutExpiry(t *testing.T) {
	t.Parallel()
	rig := newStockRig(t)
	pid := rig.product(t, product.Spec{DosageForm: "Tablet"})
	rig.batch(t, pid, monthEnd(2027, time.June), 10, 0, 0)
	noExpiry := rig.importedBatch(t, pid, batch.ImportSpec{}, 20)
	mrp := int64(25000)
	withMRP := rig.importedBatch(t, pid, batch.ImportSpec{ExpiryDate: monthEnd(2026, time.December), MRPPaise: &mrp}, 30)
	noMRP := rig.importedBatch(t, pid, batch.ImportSpec{ExpiryDate: monthEnd(2026, time.October)}, 40)
	w := windowAt(fixedNow, 1)

	fefo, err := rig.batches.ListFefoForProduct(rig.ctx, rig.tid, pid, w.MinSellable)
	require.NoError(t, err)
	require.Len(t, fefo, 2)
	require.Equal(t, withMRP.ID(), fefo[0].ID(), "soonest expiry first; the October batch has no MRP")
	for _, b := range fefo {
		require.True(t, b.HasExpiry())
	}

	incomplete, err := rig.batches.ListIncompleteForProduct(rig.ctx, rig.tid, pid, w.MinSellable)
	require.NoError(t, err)
	require.Len(t, incomplete, 2)
	require.Equal(t, noExpiry.ID(), incomplete[0].ID(), "a missing expiry is named first")
	require.Equal(t, noMRP.ID(), incomplete[1].ID())
}

func TestReserveStock_ShortBecauseOfABatchWithoutExpiryNamesIt(t *testing.T) {
	t.Parallel()
	rig := newReservationRig(t)
	stock := &stockRig{ctx: rig.ctx, tid: rig.tid, actor: rig.actor, products: adapters.NewProductRepository(repoFixture(t), rig.tx), batches: rig.batches}
	pid := stock.product(t, product.Spec{DosageForm: "Tablet"})
	waiting := stock.importedBatch(t, pid, batch.ImportSpec{}, 10)

	res, err := rig.reserve.Handle(rig.ctx, command.ReserveOrderStockCommand{RequestID: uuid.New(),
		TenantID: rig.tid, OrderID: uuid.NewString(), ActorMembershipID: rig.actor,
		Lines: []command.ReserveLine{{ProductID: pid, Quantity: 5}},
	})
	require.NoError(t, err, "a short order is handled: the shortfall is emitted, the gap is in the result")
	require.NotNil(t, res.Gap)
	require.NoError(t, res.GapUnknown)
	require.Equal(t, completeness.MissingError{
		Kind: completeness.KindBatch, RecordID: waiting.ID().String(), RecordName: waiting.BatchNumber(),
		Field: "expiry_date", Action: completeness.ActionSelling,
	}, *res.Gap)
	require.False(t, res.Reserved)
	require.Len(t, res.Shortfalls, 1, "the shortfall is still answered (and emitted)")
	got, err := rig.batches.GetByID(rig.ctx, rig.tid, waiting.ID())
	require.NoError(t, err)
	require.Zero(t, got.QuantityReserved(), "nothing reserved")

	// A batch with an expiry but no MRP is named for invoicing.
	other := stock.product(t, product.Spec{DosageForm: "Tablet"})
	noMRP := stock.importedBatch(t, other, batch.ImportSpec{ExpiryDate: monthEnd(2028, time.January)}, 10)
	res, err = rig.reserve.Handle(rig.ctx, command.ReserveOrderStockCommand{RequestID: uuid.New(),
		TenantID: rig.tid, OrderID: uuid.NewString(), ActorMembershipID: rig.actor,
		Lines: []command.ReserveLine{{ProductID: other, Quantity: 5}},
	})
	require.NoError(t, err)
	require.NotNil(t, res.Gap)
	gap := res.Gap
	require.Equal(t, noMRP.ID().String(), gap.RecordID)
	require.Equal(t, "mrp", gap.Field)
	require.Equal(t, completeness.ActionInvoicing, gap.Action)
}

// hold records a reservation of qty units of b for the order ref (the ledger rows the held-stock reads
// sum), as the reservation command writes it.
func (r *stockRig) hold(t *testing.T, b *batch.Batch, ref string, typ batch.MovementType, qty int64) {
	t.Helper()
	m, err := stockmovement.New(stockmovement.ID(ids.NewV7().String()), stockmovement.Spec{
		BatchID: b.ID(), ProductID: b.ProductID(), TenantID: r.tid, Type: typ, Quantity: qty,
		QuantityOnHandAfter: b.QuantityOnHand(), Reason: "order reservation: " + ref, ActorMembershipID: r.actor, SourceReference: &ref,
	}, fixedNow)
	require.NoError(t, err)
	movements := adapters.NewStockMovementRepository(repoFixture(t), pg.NewTransactor(repoFixture(t)))
	require.NoError(t, movements.Add(r.ctx, m))
}

// Ruling 9: the invoice asks for a held batch without a printed MRP. A batch the order no longer holds
// (released), another order's hold and a held batch with an MRP are never named; of two, the lowest
// batch number is.
func TestHeldStock_FirstHeldBatchMissingForInvoice(t *testing.T) {
	t.Parallel()
	rig := newStockRig(t)
	pid := rig.product(t, product.Spec{DosageForm: "Tablet"})
	mrp := int64(25000)
	exp := monthEnd(2027, time.June)
	withMRP := rig.importedBatch(t, pid, batch.ImportSpec{ExpiryDate: exp, MRPPaise: &mrp}, 30)
	noMRP := rig.importedBatch(t, pid, batch.ImportSpec{ExpiryDate: exp}, 30)
	released := rig.importedBatch(t, pid, batch.ImportSpec{ExpiryDate: exp}, 30)
	order, other := uuid.NewString(), uuid.NewString()
	rig.hold(t, withMRP, order, batch.MovementReservation, 5)
	rig.hold(t, released, order, batch.MovementReservation, 5)
	rig.hold(t, released, order, batch.MovementRelease, 5)
	movements := adapters.NewStockMovementRepository(repoFixture(t), pg.NewTransactor(repoFixture(t)))

	_, ok, err := movements.FirstHeldBatchMissingForInvoice(rig.ctx, rig.tid, order)
	require.NoError(t, err)
	require.False(t, ok, "the held batch has an MRP; the one without was released")

	rig.hold(t, noMRP, order, batch.MovementReservation, 5)
	rig.hold(t, released, other, batch.MovementReservation, 5)
	got, ok, err := movements.FirstHeldBatchMissingForInvoice(rig.ctx, rig.tid, order)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, query.HeldGap{Batch: query.BatchRef{ID: noMRP.ID().String(), Number: noMRP.BatchNumber()}, Field: "mrp"}, got)
}

// Ruling 9: a product whose sellable batches all lack an MRP is answered MRPMissing (it is not
// quoted); one with no sellable batch is not (it quotes from its sale rate), and one whose cheapest
// sellable batch has an MRP is priced from it.
func TestProductPrices_MRPMissingOnlyWhenSellableStockCarriesNone(t *testing.T) {
	t.Parallel()
	rig := newStockRig(t)
	mrp := int64(25000)
	exp := monthEnd(2027, time.June)
	noMRP := rig.product(t, product.Spec{DosageForm: "Tablet", DefaultSaleRatePaise: 9000})
	first, second := rig.importedBatch(t, noMRP, batch.ImportSpec{ExpiryDate: exp}, 10), rig.importedBatch(t, noMRP, batch.ImportSpec{ExpiryDate: exp}, 10)
	if second.ID().String() < first.ID().String() {
		first = second
	}
	mixed := rig.product(t, product.Spec{DosageForm: "Tablet", DefaultSaleRatePaise: 9000})
	rig.importedBatch(t, mixed, batch.ImportSpec{ExpiryDate: exp}, 10)
	rig.importedBatch(t, mixed, batch.ImportSpec{ExpiryDate: exp, MRPPaise: &mrp}, 10)
	noStock := rig.product(t, product.Spec{DosageForm: "Tablet", DefaultSaleRatePaise: 9000})
	rig.importedBatch(t, noStock, batch.ImportSpec{ExpiryDate: exp}, 0)

	prices, err := adapters.NewProductReader(repoFixture(t), pg.NewTransactor(repoFixture(t))).
		ProductPrices(rig.ctx, rig.tid, []string{noMRP.String(), mixed.String(), noStock.String()}, fixedNow)
	require.NoError(t, err)
	byID := map[string]query.ProductPrice{}
	for _, p := range prices {
		byID[p.ProductID] = p
	}
	require.True(t, byID[noMRP.String()].MRPMissing)
	require.Zero(t, byID[noMRP.String()].MrpPaise)
	require.Equal(t, query.BatchRef{ID: first.ID().String(), Number: first.BatchNumber()}, byID[noMRP.String()].MRPMissingBatch,
		"the sellable batch to fill: the oldest, its lowest id (review t4 m2)")
	require.False(t, byID[mixed.String()].MRPMissing)
	require.Zero(t, byID[mixed.String()].MRPMissingBatch, "names a batch only when the MRP is missing")
	require.Equal(t, mrp, byID[mixed.String()].MrpPaise, "the lowest MRP among the batches that carry one")
	require.False(t, byID[noStock.String()].MRPMissing, "no sellable stock: quoted as before")
}
