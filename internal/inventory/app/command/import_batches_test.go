package command_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/app/policytest"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch/batchtest"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product/producttest"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement/stockmovementtest"
	"github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
)

type batchWorld struct {
	h         command.ImportBatchesHandler
	batches   *batchtest.FakeRepository
	movements *stockmovementtest.FakeRepository
	products  *producttest.FakeRepository
	suppliers *fakeSuppliers
	events    *fakeEvents
	tid       tenant.ID
	actor     bulkimport.Actor
	// product is the record product key "1001" landed as by an earlier chunk.
	product product.ID
}

func newBatchWorld(t *testing.T, suppliers ...command.SupplierFact) batchWorld {
	t.Helper()
	pol, _, _ := catalogPolicy(commercepolicy.DrugScheduleOptional)
	w := batchWorld{batches: newFakeBatchRepo(), products: newFakeProductRepo(), movements: newFakeMovementRepo(), suppliers: newFakeSuppliers(suppliers...),
		events: &fakeEvents{}, tid: newTenantID(t), actor: bulkimport.Actor{MembershipID: uuid.MustParse(newMembershipID(t).String())}}
	w.product = landedProduct(t, w.products, w.tid, "1001").ID()
	w.h = command.NewImportBatchesHandler(&fakeUoW{}, w.batches, w.products, w.movements, pol, w.suppliers, newFakeHeldRows(), w.events,
		func() time.Time { return fixedNow }, testNewBatchID, testNewMovementID, uuid.New)
	return w
}

func (w batchWorld) run(t *testing.T, dryRun bool, assume map[bulkimport.Kind][]string, rows ...command.ImportBatchRow) bulkimport.LandingResult {
	t.Helper()
	res, err := w.h.Handle(t.Context(), command.ImportBatchesCommand{
		TenantID: w.tid, Actor: w.actor, CommandID: uuid.New(),
		Request: bulkimport.LandingRequest[command.ImportBatchRow]{DryRun: dryRun, ImportID: uuid.New(), FileName: "nemo.xlsx", LastChunk: true, AssumeKeys: assume, Rows: rows},
	})
	require.NoError(t, err)
	require.Len(t, res.Rows, len(rows))
	return res
}

func (w batchWorld) commit(t *testing.T, rows ...command.ImportBatchRow) bulkimport.LandingResult {
	t.Helper()
	return w.run(t, false, nil, rows...)
}

func (w batchWorld) stored(t *testing.T, id string) *batch.Batch {
	t.Helper()
	b, err := w.batches.GetByID(t.Context(), w.tid, batch.ID(id))
	require.NoError(t, err)
	return b
}

func (w batchWorld) movementsOf(id string) []*stockmovement.Movement {
	var out []*stockmovement.Movement
	for _, m := range w.movements.Movements {
		if m.BatchID().String() == id {
			out = append(out, m)
		}
	}
	return out
}

func batchRow(key, productKey, number string, opts ...func(*command.ImportBatchRow)) command.ImportBatchRow {
	r := command.ImportBatchRow{Key: key, ProductKey: productKey, BatchNumber: number}
	for _, o := range opts {
		o(&r)
	}
	return r
}

func expiry(v string) func(*command.ImportBatchRow) {
	return func(r *command.ImportBatchRow) { r.Expiry = v }
}
func stock(v string) func(*command.ImportBatchRow) {
	return func(r *command.ImportBatchRow) { r.OpeningStock = v }
}
func batchMaker(name, key, licence string) func(*command.ImportBatchRow) {
	return func(r *command.ImportBatchRow) {
		r.ManufacturerName, r.ManufacturerKey, r.ManufacturingLicenceNumber = name, key, licence
	}
}

// printed fills every printed field but the ones a test is about.
func printed(r *command.ImportBatchRow) {
	r.Expiry, r.MRP, r.PurchasePrice = "2027-03", "120.50", "80"
	r.ManufacturerName, r.ManufacturingLicenceNumber = "Medisun Labs", "ML-1"
}

func TestImportBatches_OwnerRulesForProblemRows(t *testing.T) {
	t.Parallel()
	w := newBatchWorld(t)
	res := w.commit(t,
		batchRow("B1", "1001", "NB1", expiry("2027-03"), stock("-5")),
		batchRow("B2", "1001", "NB2", expiry("2025-01"), stock("10")),
		batchRow("B3", "1001", "NB3", expiry("2027-03"), stock("2.5")),
		batchRow("B4", "P9", "NB4"),
		batchRow("B5", "1001", "NB5", stock("10")))
	require.Equal(t, []completeness.Note{{Field: "opening_stock", Code: "negative_stock_zeroed", Original: "-5"}}, res.Rows[0].Notes)
	require.Equal(t, []completeness.Note{{Field: "opening_stock", Code: "expired_no_stock", Original: "10"}}, res.Rows[1].Notes)
	require.Equal(t, []completeness.Note{{Field: "opening_stock", Code: "not_whole", Original: "2.5"}}, res.Rows[2].Notes, "a fraction lands with no stock, never rounded")
	require.Zero(t, w.stored(t, res.Rows[2].ID).QuantityOnHand())
	require.Equal(t, bulkimport.Reason{Code: "waiting_for", Field: "product_key", Ref: &bulkimport.Ref{Kind: "products", SourceKey: "P9"}}, res.Rows[3].Reasons[0])
	require.Equal(t, bulkimport.StateIncomplete, res.Rows[1].State, "an expired batch still lands, without its stock")
	require.Equal(t, bulkimport.StateIncomplete, res.Rows[4].State)
	require.Contains(t, fieldsOf(res.Rows[4]), "expiry_date")

	require.Zero(t, w.stored(t, res.Rows[0].ID).QuantityOnHand())
	require.Zero(t, w.stored(t, res.Rows[1].ID).QuantityOnHand())
	require.Empty(t, w.movementsOf(res.Rows[1].ID), "an expired batch takes no stock")
	b5 := w.stored(t, res.Rows[4].ID)
	require.Equal(t, int64(10), b5.QuantityOnHand(), "a batch without an expiry still takes its stock in")
	moves := w.movementsOf(b5.ID().String())
	require.Len(t, moves, 1)
	require.Equal(t, int64(10), moves[0].Quantity())
	require.Equal(t, int64(10), moves[0].QuantityOnHandAfter())
	require.Equal(t, batch.MovementInbound, moves[0].Type())
	require.Equal(t, command.OpeningStockReason, moves[0].Reason())
	require.NotNil(t, moves[0].SourceReference(), "the movement names the import that posted it")
	require.Equal(t, "import:"+res.ImportID.String(), *moves[0].SourceReference())
	require.Equal(t, w.product, b5.ProductID())
	facts := chunkFacts(t, w.events.got[0])
	require.Equal(t, []string{"B4"}, heldKeys(facts))
	require.Equal(t, &bulkimport.Ref{Kind: bulkimport.KindProducts, SourceKey: "P9"}, facts.Holds[0].WaitingFor)
}

func TestImportBatches_ACompleteRowIsCreated(t *testing.T) {
	t.Parallel()
	w := newBatchWorld(t)
	res := w.commit(t, batchRow("B1", "1001", "NB1", printed, stock("12"), func(r *command.ImportBatchRow) { r.ManufactureDate = "2026-01-15" }))
	require.Equal(t, bulkimport.StateCreated, res.Rows[0].State)
	require.Empty(t, res.Rows[0].Notes)
	b := w.stored(t, res.Rows[0].ID)
	require.Equal(t, time.Date(2027, 3, 31, 0, 0, 0, 0, time.UTC), b.ExpiryDate(), "YYYY-MM is the month's last day")
	require.Equal(t, time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC), b.ManufactureDate())
	mrp, ok := b.MRPPaise()
	require.True(t, ok)
	require.Equal(t, int64(12050), mrp)
	pp, ok := b.PurchasePricePaise()
	require.True(t, ok)
	require.Equal(t, int64(8000), pp)
	require.Equal(t, int64(12), b.QuantityOnHand())
}

func TestImportBatches_InvalidOptionalValuesAreDroppedWithANote(t *testing.T) {
	t.Parallel()
	w := newBatchWorld(t)
	res := w.commit(t, batchRow("B1", "1001", "NB1", printed, func(r *command.ImportBatchRow) {
		r.Expiry, r.ManufactureDate, r.MRP, r.PurchasePrice = "March 2027", "2026-13-01", "-4", "abc"
	}), batchRow("B2", "1001", "NB2", printed, func(r *command.ImportBatchRow) { r.ManufactureDate = "2026-06-01" }))
	require.Equal(t, bulkimport.StateIncomplete, res.Rows[0].State)
	require.ElementsMatch(t, []completeness.Note{
		{Field: "expiry_date", Code: "invalid", Original: "March 2027"},
		{Field: "manufacture_date", Code: "invalid", Original: "2026-13-01"},
		{Field: "mrp", Code: "invalid", Original: "-4"},
		{Field: "purchase_price", Code: "invalid", Original: "abc"},
	}, res.Rows[0].Notes)
	require.Equal(t, []string{"expiry_date", "mrp", "purchase_price"}, fieldsOf(res.Rows[0]))
	require.Equal(t, bulkimport.StateCreated, res.Rows[1].State, "a manufacture date is never a gap")
	require.Equal(t, []completeness.Note{{Field: "manufacture_date", Code: "in_future", Original: "2026-06-01"}}, res.Rows[1].Notes)
	require.True(t, w.stored(t, res.Rows[1].ID).ManufactureDate().IsZero())
}

func TestImportBatches_ABatchNumberClash(t *testing.T) {
	t.Parallel()
	w := newBatchWorld(t)
	p := landedProduct(t, w.products, w.tid, "2002")
	held := seedBatch(t, w.batches, p, newMembershipID(t), "NB1")
	res := w.commit(t,
		batchRow("B1", "2002", "NB1"),
		batchRow("B2", "1001", "NB1"),
		batchRow("B3", "1001", "NB1"),
		batchRow("B4", "", "NB4"))
	require.Equal(t, []bulkimport.State{"to_fix", "incomplete", "to_fix", "to_fix"}, states(res))
	require.Equal(t, bulkimport.Reason{Code: "clashes_with", Field: "batch_number", RecordID: held.ID().String()}, res.Rows[0].Reasons[0])
	require.Equal(t, bulkimport.Reason{Code: "clashes_with", Field: "batch_number", Ref: &bulkimport.Ref{Kind: "batches", SourceKey: "B2"}, RecordID: res.Rows[1].ID}, res.Rows[2].Reasons[0],
		"the first row of the chunk holds the number under that product")
	require.Equal(t, bulkimport.Reason{Code: "required", Field: "product_key"}, res.Rows[3].Reasons[0], "preflight m15")
}

func TestImportBatches_AProductKeyNeverResolvesToASupplier(t *testing.T) {
	t.Parallel()
	w := newBatchWorld(t)
	w.suppliers.keys["3003"] = uuid.NewString() // a supplier key: never a product's
	res := w.commit(t, batchRow("B1", "3003", "NB1"))
	require.Equal(t, bulkimport.StateToFix, res.Rows[0].State)
	require.Equal(t, bulkimport.Reason{Code: "waiting_for", Field: "product_key", Ref: &bulkimport.Ref{Kind: bulkimport.KindProducts, SourceKey: "3003"}}, res.Rows[0].Reasons[0])
}

func TestImportBatches_DryRunTrustsAssumedProducts(t *testing.T) {
	t.Parallel()
	w := newBatchWorld(t)
	res := w.run(t, true, map[bulkimport.Kind][]string{bulkimport.KindProducts: {"P7"}},
		batchRow("B1", "P7", "NB1", printed, stock("5")),
		batchRow("B2", "P8", "NB2", printed),
		batchRow("B3", "P7", "NB3"))
	require.Equal(t, []bulkimport.State{"created", "to_fix", "incomplete"}, states(res))
	require.Empty(t, res.Rows[0].ID)
	require.Empty(t, w.batches.Batches)
	require.Empty(t, w.movements.Movements)
	require.Empty(t, w.events.got)
}

func TestImportBatches_SupplierLinkIsInformation(t *testing.T) {
	t.Parallel()
	medisun := command.SupplierFact{ID: uuid.NewString(), Name: "Medisun Labs", MfgLicence: "ML-77"}
	aster := command.SupplierFact{ID: uuid.NewString(), Name: "Aster Pharma"}
	w := newBatchWorld(t, medisun, aster)
	w.suppliers.keys["S1"] = medisun.ID
	full := func(r *command.ImportBatchRow) { r.Expiry, r.MRP, r.PurchasePrice = "2027-03", "10", "5" }
	res := w.commit(t,
		batchRow("B1", "1001", "NB1", full, batchMaker("", "S1", "")),
		batchRow("B2", "1001", "NB2", full, batchMaker("Printed Name", "S1", "PL-9")),
		batchRow("B3", "1001", "NB3", full, batchMaker("aster pharma", "", "")),
		batchRow("B4", "1001", "NB4", full, batchMaker("Unknown Maker", "S9", "UL-1")))
	require.Equal(t, []bulkimport.State{"created", "created", "incomplete", "created"}, states(res), "the link never blocks")

	b1 := w.stored(t, res.Rows[0].ID)
	require.Equal(t, medisun.ID, b1.SupplierID())
	require.Equal(t, "Medisun Labs", b1.ManufacturerName(), "empty text takes the supplier's name and licence")
	require.Equal(t, "ML-77", b1.ManufacturingLicenceNumber())

	b2 := w.stored(t, res.Rows[1].ID)
	require.Equal(t, medisun.ID, b2.SupplierID())
	require.Equal(t, "Printed Name", b2.ManufacturerName(), "the printed text stays")
	require.Equal(t, "PL-9", b2.ManufacturingLicenceNumber())

	b3 := w.stored(t, res.Rows[2].ID)
	require.Equal(t, aster.ID, b3.SupplierID())
	require.Equal(t, "aster pharma", b3.ManufacturerName())
	require.Equal(t, []string{"manufacturing_licence_number"}, fieldsOf(res.Rows[2]), "a supplier without a licence leaves a gap (Task 3)")

	b4 := w.stored(t, res.Rows[3].ID)
	require.Empty(t, b4.SupplierID())
	require.Equal(t, "Unknown Maker", b4.ManufacturerName())
}

// The supplier's licence is the supplier's maker's: it fills an empty licence only when the printed
// name is empty or is the supplier's own (case ignored), never beside another maker's name (review m1).
func TestImportBatches_TheSuppliersLicenceGoesOnlyWithItsName(t *testing.T) {
	t.Parallel()
	medisun := command.SupplierFact{ID: uuid.NewString(), Name: "Medisun Labs", MfgLicence: "ML-77"}
	w := newBatchWorld(t, medisun)
	w.suppliers.keys["S1"] = medisun.ID
	full := func(r *command.ImportBatchRow) { r.Expiry, r.MRP, r.PurchasePrice = "2027-03", "10", "5" }
	res := w.commit(t,
		batchRow("B1", "1001", "NB1", full, batchMaker("MEDISUN LABS", "S1", "")),
		batchRow("B2", "1001", "NB2", full, batchMaker("Other Maker", "S1", "")))
	require.Equal(t, []bulkimport.State{"created", "incomplete"}, states(res))

	same := w.stored(t, res.Rows[0].ID)
	require.Equal(t, "MEDISUN LABS", same.ManufacturerName(), "the printed text stays")
	require.Equal(t, "ML-77", same.ManufacturingLicenceNumber(), "the same maker takes the supplier's licence")

	other := w.stored(t, res.Rows[1].ID)
	require.Equal(t, medisun.ID, other.SupplierID(), "the key still links the supplier")
	require.Equal(t, "Other Maker", other.ManufacturerName())
	require.Empty(t, other.ManufacturingLicenceNumber(), "another maker's name never gets this supplier's licence")
	require.Equal(t, []string{"manufacturing_licence_number"}, fieldsOf(res.Rows[1]))
}

// A dry run takes a maker key the importer assumes an earlier chunk lands (assume_keys[suppliers])
// as a supplier it links on commit (review m2): with no printed maker, the supplier's name (and, its
// name being the batch's, its licence) is not reported missing. Beside a printed name the licence
// cannot be known, so it stays a gap. A commit never assumes.
func TestImportBatches_ADryRunHonoursAssumedMakers(t *testing.T) {
	t.Parallel()
	w := newBatchWorld(t)
	full := func(r *command.ImportBatchRow) { r.Expiry, r.MRP, r.PurchasePrice = "2027-03", "10", "5" }
	rows := []command.ImportBatchRow{
		batchRow("B1", "1001", "NB1", full, batchMaker("", "S5", "")),
		batchRow("B2", "1001", "NB2", full, batchMaker("Other Maker", "S5", "")),
		batchRow("B3", "1001", "NB3", full, batchMaker("", "S6", "")),
	}
	dry := w.run(t, true, map[bulkimport.Kind][]string{bulkimport.KindSuppliers: {"S5"}}, rows...)
	require.Equal(t, []bulkimport.State{"created", "incomplete", "incomplete"}, states(dry))
	require.Equal(t, []string{"manufacturing_licence_number"}, fieldsOf(dry.Rows[1]))
	require.Equal(t, []string{"manufacturer_name", "manufacturing_licence_number"}, fieldsOf(dry.Rows[2]), "an unknown key resolves nothing")

	commit := w.run(t, false, map[bulkimport.Kind][]string{bulkimport.KindSuppliers: {"S5"}}, rows...)
	require.Equal(t, []bulkimport.State{"incomplete", "incomplete", "incomplete"}, states(commit), "a commit links only landed suppliers")
}

// A record the domain refuses after the import normalised its values is a defect, never the row's
// fault: the chunk fails whole and nothing is written, rather than a to-fix reason naming no field
// (review m4).
func TestImportBatches_ARecordTheDomainRefusesFailsTheChunk(t *testing.T) {
	t.Parallel()
	w := newBatchWorld(t)
	pol, _, _ := catalogPolicy(commercepolicy.DrugScheduleOptional)
	h := command.NewImportBatchesHandler(&fakeUoW{}, w.batches, w.products, w.movements, pol, newFakeSuppliers(), newFakeHeldRows(), w.events,
		func() time.Time { return fixedNow }, func() batch.ID { return "not-a-uuid" }, testNewMovementID, uuid.New)
	_, err := h.Handle(t.Context(), command.ImportBatchesCommand{TenantID: w.tid, Actor: w.actor, CommandID: uuid.New(),
		Request: bulkimport.LandingRequest[command.ImportBatchRow]{ImportID: uuid.New(), Rows: []command.ImportBatchRow{batchRow("B1", "1001", "NB1", printed)}}})
	require.ErrorIs(t, err, batch.ErrInvalid)
	require.Empty(t, w.batches.Batches)
	require.Empty(t, w.events.got)
}

func TestImportBatches_CommitClaimsAndEmitsOneEvent(t *testing.T) {
	t.Parallel()
	w := newBatchWorld(t)
	res := w.commit(t, batchRow("B1", "1001", "NB1", printed, stock("3")), batchRow("B2", "1001", "NB2"), batchRow("B3", "P9", "NB3"))
	require.Equal(t, []bulkimport.State{"created", "incomplete", "to_fix"}, states(res))
	require.Len(t, w.events.got, 1)
	require.Equal(t, []bulkimport.Claim{{SourceKey: "B1", RecordID: res.Rows[0].ID}, {SourceKey: "B2", RecordID: res.Rows[1].ID, Incomplete: true}},
		chunkFacts(t, w.events.got[0]).Claims, "the chunk event carries the keys the records now hold")
	ev, ok := w.events.got[0].(integrationevents.BatchesImportedV1)
	require.True(t, ok)
	require.Equal(t, bulkimport.KindBatches, ev.Kind)
	require.Equal(t, 2, ev.Created)
	require.Equal(t, 1, ev.Incomplete)
	require.Equal(t, 1, ev.Failed)
	require.False(t, ev.Retry)
	require.Equal(t, []uuid.UUID{uuid.MustParse(res.Rows[0].ID), uuid.MustParse(res.Rows[1].ID)}, ev.BatchIDs)
}

func TestImportBatches_LeadKartStaffPostTheOpeningStock(t *testing.T) {
	t.Parallel()
	w := newBatchWorld(t)
	operator := uuid.New()
	w.actor = bulkimport.Actor{OperatorPersonID: operator}
	res := w.commit(t, batchRow("B1", "1001", "NB1", printed, stock("4")))
	b := w.stored(t, res.Rows[0].ID)
	require.Equal(t, operator, b.OperatorPersonID())
	moves := w.movementsOf(res.Rows[0].ID)
	require.Len(t, moves, 1)
	require.Equal(t, operator, moves[0].OperatorPersonID())
	require.True(t, moves[0].ActorMembershipID().IsZero())
}

func TestImportBatches_ACommitWithoutACommandIDIsRefused(t *testing.T) {
	t.Parallel()
	w := newBatchWorld(t)
	_, err := w.h.Handle(t.Context(), command.ImportBatchesCommand{TenantID: w.tid, Actor: w.actor,
		Request: bulkimport.LandingRequest[command.ImportBatchRow]{ImportID: uuid.New(), Rows: []command.ImportBatchRow{batchRow("B1", "1001", "NB1")}}})
	require.ErrorIs(t, err, bulkimport.ErrCommandIDRequired)
}

// The import and the hand-made batch share one inbound rule, [receiving.Receive]: what the create
// path refuses, the import lands with a note (never a second, divergent judgement).
func TestImportBatches_UsesTheOneInboundRule(t *testing.T) {
	t.Parallel()
	w := newBatchWorld(t)
	productRepo := newFakeProductRepo()
	actor := newMembershipID(t)
	p := seedProduct(t, productRepo, w.tid, actor, "RULE-1")
	byHand := command.NewAddBatchHandler(&fakeUoW{}, productRepo, w.batches, w.movements, policytest.Default(),
		func() time.Time { return fixedNow }, testNewBatchID, testNewMovementID)

	// an expired batch with stock: refused by hand, landed without its stock by import
	_, err := byHand.Handle(t.Context(), command.AddBatchCommand{
		TenantID: w.tid, ProductID: p.ID(), ActorMembershipID: actor, BatchNumber: "OLD",
		ExpiryDate: time.Date(2025, 1, 31, 0, 0, 0, 0, time.UTC), ManufacturerName: "Acme", ManufacturingLicenceNumber: "ML-1",
		MRPPaise: 100, PurchasePricePaise: 50, InitialQuantity: 10,
	})
	require.ErrorIs(t, err, batch.ErrExpired)
	res := w.commit(t, batchRow("O1", "1001", "OLD", expiry("2025-01"), stock("10")))
	require.Equal(t, []completeness.Note{{Field: "opening_stock", Code: "expired_no_stock", Original: "10"}}, res.Rows[0].Notes)
	require.Empty(t, w.movementsOf(res.Rows[0].ID))
	require.Zero(t, w.stored(t, res.Rows[0].ID).QuantityOnHand())
}

func TestImportBatches_AMakerKeyNotYetLandedIsKeptToLinkLater(t *testing.T) {
	t.Parallel()
	medisun := command.SupplierFact{ID: uuid.NewString(), Name: "Medisun Labs", MfgLicence: "ML-1"}
	w := newBatchWorld(t, medisun)
	w.suppliers.keys["S1"] = medisun.ID
	res := w.commit(t,
		batchRow("B1", "1001", "NB1", batchMaker("", "S1", "")),
		batchRow("B2", "1001", "NB2", batchMaker("", " S9 ", "")),
		batchRow("B3", "1001", "NB3", batchMaker("Printed", "", "")))
	require.Empty(t, w.stored(t, res.Rows[0].ID).PendingMakerKey(), "a maker that landed is linked: nothing waits")
	require.Equal(t, medisun.ID, w.stored(t, res.Rows[0].ID).SupplierID())
	held := w.stored(t, res.Rows[1].ID)
	require.Equal(t, "S9", held.PendingMakerKey(), "the key the row named, trimmed")
	require.Empty(t, held.SupplierID())
	require.Empty(t, w.stored(t, res.Rows[2].ID).PendingMakerKey(), "a name alone has no key to wait on")
}

func fieldsOfBatch(b *batch.Batch) []string { return completeness.Fields(b.MissingFields()) }
