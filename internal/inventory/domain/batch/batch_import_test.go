package batch_test

import (
	"errors"
	"github.com/google/uuid"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/stretchr/testify/require"
	"strings"
	"testing"
	"time"
)

func ptr[T any](v T) *T { return &v }

func importedBatch(t *testing.T, spec batch.ImportSpec) *batch.Batch {
	t.Helper()
	id, pid, tid, actor := freshIDs(t)
	b, err := batch.NewImported(id, pid, tid, actor, uuid.Nil, testOrigin(), spec, fixedNow)
	require.NoError(t, err)
	return b
}

func TestImport_BatchWithoutExpiryTakesStockButCannotBeReserved(t *testing.T) {
	t.Parallel()
	today := fixedNow
	b := importedBatch(t, batch.ImportSpec{BatchNumber: "NB24"})
	require.NoError(t, b.ApplyMovement(batch.MovementInbound, 10, fixedNow, today))
	require.ErrorIs(t, b.ApplyMovement(batch.MovementReservation, 1, fixedNow, today), batch.ErrExpiryMissing)
	require.Equal(t, []string{"expiry_date", "mrp", "purchase_price", "manufacturer_name", "manufacturing_licence_number"}, completeness.Fields(b.MissingFields()))
	require.Len(t, b.PullEvents(), 1) // Registered only
	require.False(t, b.HasExpiry())
}

func TestImport_BatchWithoutExpiryNeverLeavesAsASale(t *testing.T) {
	t.Parallel()
	b := importedBatch(t, batch.ImportSpec{BatchNumber: "NB24"})
	require.NoError(t, b.ApplyMovement(batch.MovementInbound, 10, fixedNow, fixedNow))
	require.ErrorIs(t, b.ApplyMovement(batch.MovementOutbound, 1, fixedNow, fixedNow), batch.ErrExpiryMissing)
	require.NoError(t, b.ApplyMovement(batch.MovementAdjustment, -1, fixedNow, fixedNow), "a count correction down is allowed (preflight M11)")
	require.NoError(t, b.ApplyMovement(batch.MovementAdjustment, 2, fixedNow, fixedNow), "a count correction up is allowed")
	require.NoError(t, b.ApplyMovement(batch.MovementQuarantine, 3, fixedNow, fixedNow), "it may be set apart")
	require.NoError(t, b.ApplyMovement(batch.MovementWriteOff, 1, fixedNow, fixedNow))
	require.Equal(t, int64(10), b.QuantityOnHand())
	require.False(t, b.IsPastPrintedExpiry(fixedNow.AddDate(50, 0, 0)), "no expiry is never past it")
}

func TestImport_MissingFieldsCarryWhatTheyBlock(t *testing.T) {
	t.Parallel()
	b := importedBatch(t, batch.ImportSpec{BatchNumber: "NB24"})
	for _, g := range b.MissingFields() {
		require.Equal(t, completeness.GapOf(completeness.KindBatch, g.Field), g)
	}
}

func TestImport_KeepsEveryGivenField(t *testing.T) {
	t.Parallel()
	mfg, exp := farFutureDates()
	supplier := ids.NewV7().String()
	b := importedBatch(t, batch.ImportSpec{
		BatchNumber: " NB24 ", ExpiryDate: exp, ManufactureDate: mfg, ManufacturerName: "Nemo Labs",
		ManufacturingLicenceNumber: "ML-1", SupplierID: supplier, MRPPaise: ptr(int64(0)), PurchasePricePaise: ptr(int64(900)),
	})
	require.Empty(t, b.MissingFields())
	require.Equal(t, "NB24", b.BatchNumber())
	require.Equal(t, supplier, b.SupplierID())
	mrp, ok := b.MRPPaise()
	require.True(t, ok, "an MRP of 0 is an MRP")
	require.Equal(t, int64(0), mrp)
	require.Equal(t, mfg, b.ManufactureDate())
	require.True(t, b.HasExpiry())
}

func TestImport_RefusesAnInvalidValue(t *testing.T) {
	t.Parallel()
	mfg, exp := farFutureDates()
	id, pid, tid, actor := freshIDs(t)
	for name, spec := range map[string]batch.ImportSpec{
		"expiry not a month end":  {BatchNumber: "B", ExpiryDate: time.Date(2028, 1, 1, 0, 0, 0, 0, time.UTC)},
		"expiry before mfg":       {BatchNumber: "B", ExpiryDate: exp, ManufactureDate: exp.AddDate(1, 0, 0)},
		"negative mrp":            {BatchNumber: "B", MRPPaise: ptr(int64(-1))},
		"supplier not a uuid":     {BatchNumber: "B", SupplierID: "S1"},
		"manufacturer too long":   {BatchNumber: "B", ManufacturerName: strings.Repeat("m", 201)},
		"negative purchase price": {BatchNumber: "B", ManufactureDate: mfg, PurchasePricePaise: ptr(int64(-1))},
	} {
		_, err := batch.NewImported(id, pid, tid, actor, uuid.Nil, testOrigin(), spec, fixedNow)
		require.ErrorIs(t, err, batch.ErrInvalid, name)
	}
}

func TestNew_ManufactureDateIsOptional(t *testing.T) {
	t.Parallel()
	bid, pid, tid, actor := freshIDs(t)
	spec := validBatchSpec()
	spec.ManufactureDate = time.Time{}
	b, err := batch.New(bid, pid, tid, actor, spec, fixedNow)
	require.NoError(t, err)
	require.True(t, b.ManufactureDate().IsZero())
	require.Empty(t, b.MissingFields(), "manufacture date is never a missing field")
}

func TestNormaliseImport_DropsInvalidOptionalWithANote(t *testing.T) {
	t.Parallel()
	_, exp := farFutureDates()
	notMonthEnd := time.Date(2028, 1, 15, 0, 0, 0, 0, time.UTC)
	spec, notes := batch.NormaliseImport(batch.ImportSpec{
		BatchNumber: "NB24", ExpiryDate: notMonthEnd, ManufactureDate: exp.AddDate(0, 1, 0),
		ManufacturerName: strings.Repeat("m", 201), ManufacturingLicenceNumber: strings.Repeat("l", 101),
		SupplierID: "S1", MRPPaise: ptr(int64(-1)), PurchasePricePaise: ptr(int64(-2)),
	})
	require.Equal(t, "NB24", spec.BatchNumber)
	require.True(t, spec.ExpiryDate.IsZero())
	require.False(t, spec.ManufactureDate.IsZero(), "without an expiry the manufacture date stands")
	require.Empty(t, spec.ManufacturerName)
	require.Empty(t, spec.ManufacturingLicenceNumber)
	require.Empty(t, spec.SupplierID)
	require.Nil(t, spec.MRPPaise)
	require.Nil(t, spec.PurchasePricePaise)
	require.Equal(t, []completeness.Note{
		{Field: "expiry_date", Code: "invalid", Original: "2028-01-15"},
		{Field: "manufacturer_name", Code: "too_long", Original: strings.Repeat("m", 201)},
		{Field: "manufacturing_licence_number", Code: "too_long", Original: strings.Repeat("l", 101)},
		{Field: "supplier_id", Code: "invalid", Original: "S1"},
		{Field: "mrp", Code: "invalid", Original: "-1"},
		{Field: "purchase_price", Code: "invalid", Original: "-2"},
	}, notes)
	id, pid, tid, actor := freshIDs(t)
	_, err := batch.NewImported(id, pid, tid, actor, uuid.Nil, testOrigin(), spec, fixedNow)
	require.NoError(t, err, "a normalised spec always imports")
}

func TestNormaliseImport_DropsAManufactureDateNotBeforeTheExpiry(t *testing.T) {
	t.Parallel()
	_, exp := farFutureDates()
	spec, notes := batch.NormaliseImport(batch.ImportSpec{BatchNumber: "NB24", ExpiryDate: exp, ManufactureDate: exp})
	require.Equal(t, exp, spec.ExpiryDate)
	require.True(t, spec.ManufactureDate.IsZero())
	require.Equal(t, []completeness.Note{{Field: "manufacture_date", Code: "invalid", Original: "2028-01-31"}}, notes)
}

func TestFill_BatchIsFillOnly(t *testing.T) {
	t.Parallel()
	_, _, _, filler := freshIDs(t)
	b := importedBatch(t, batch.ImportSpec{BatchNumber: "NB24"})
	require.NoError(t, b.ApplyMovement(batch.MovementInbound, 10, fixedNow, fixedNow))
	mfg, exp := farFutureDates()
	later := fixedNow.Add(1)
	version := b.Version()
	require.NoError(t, b.Fill(filler, batch.Fill{ExpiryDate: &exp, MRPPaise: ptr(int64(5000)), ManufacturerName: ptr(" Nemo ")}, later))
	require.Equal(t, exp, b.ExpiryDate())
	require.Equal(t, "Nemo", b.ManufacturerName())
	require.Equal(t, later, b.UpdatedAt())
	require.Equal(t, version+1, b.Version())
	require.Equal(t, []string{"purchase_price", "manufacturing_licence_number"}, completeness.Fields(b.MissingFields()))
	require.NoError(t, b.ApplyMovement(batch.MovementReservation, 1, later, fixedNow), "with an expiry it can be reserved")

	other := exp.AddDate(0, 2, 0)
	err := b.Fill(filler, batch.Fill{ExpiryDate: &other, MRPPaise: ptr(int64(1))}, later)
	require.ErrorIs(t, err, completeness.ErrAlreadySet)
	var set *completeness.AlreadySetError
	require.ErrorAs(t, err, &set)
	require.Equal(t, []string{"expiry_date", "mrp"}, set.Fields)
	require.NoError(t, b.Fill(filler, batch.Fill{ExpiryDate: &exp}, later), "the same value is no change")
	// Manufacture date is fill-only too, and must come before the expiry.
	require.ErrorIs(t, b.Fill(filler, batch.Fill{ManufactureDate: &exp}, later), batch.ErrInvalid)
	require.NoError(t, b.Fill(filler, batch.Fill{ManufactureDate: &mfg}, later))
	require.ErrorIs(t, b.Fill(filler, batch.Fill{ManufactureDate: ptr(mfg.AddDate(0, 0, 1))}, later), completeness.ErrAlreadySet)
}

// A stored price the author may not read is never confirmed: the right guess is refused like a wrong one.
func TestFill_HiddenPriceRefusesEvenTheStoredValue(t *testing.T) {
	t.Parallel()
	_, _, _, filler := freshIDs(t)
	b := importedBatch(t, batch.ImportSpec{BatchNumber: "NB24", PurchasePricePaise: ptr(int64(150))})
	for _, guess := range []int64{150, 151} {
		err := b.Fill(filler, batch.Fill{PurchasePricePaise: &guess, PriceHidden: true}, fixedNow)
		require.ErrorIs(t, err, completeness.ErrAlreadySet, guess)
	}
	require.NoError(t, b.Fill(filler, batch.Fill{PurchasePricePaise: ptr(int64(150))}, fixedNow), "a reader repeating it is no change")
}

func TestFill_BatchValidatesAndChangesNothingOnRefusal(t *testing.T) {
	t.Parallel()
	_, _, _, filler := freshIDs(t)
	b := importedBatch(t, batch.ImportSpec{BatchNumber: "NB24"})
	notMonthEnd := time.Date(2028, 1, 15, 0, 0, 0, 0, time.UTC)
	require.ErrorIs(t, b.Fill(filler, batch.Fill{ExpiryDate: &notMonthEnd}, fixedNow), batch.ErrInvalid)
	require.ErrorIs(t, b.Fill(filler, batch.Fill{ManufacturerName: ptr("  ")}, fixedNow), batch.ErrInvalid, "a fill never clears")
	require.ErrorIs(t, b.Fill(filler, batch.Fill{MRPPaise: ptr(int64(5)), PurchasePricePaise: ptr(int64(-1))}, fixedNow), batch.ErrInvalid)
	_, hasMRP := b.MRPPaise()
	require.False(t, hasMRP)
	require.Len(t, b.MissingFields(), 5)
}

// Imports run as a member of the company or as LeadKart staff inside operator scope (ADR 0080,
// preflight H1): exactly one of the two is the author.
func TestImport_RecordsExactlyOneAuthor(t *testing.T) {
	t.Parallel()
	id, pid, tid, actor := freshIDs(t)
	operator := uuid.New()
	spec := batch.ImportSpec{BatchNumber: "B1"}

	byStaff, err := batch.NewImported(id, pid, tid, "", operator, testOrigin(), spec, fixedNow)
	require.NoError(t, err)
	require.True(t, byStaff.CreatedBy().IsZero())
	require.Equal(t, operator, byStaff.OperatorPersonID())

	byMember, err := batch.NewImported(id, pid, tid, actor, uuid.Nil, testOrigin(), spec, fixedNow)
	require.NoError(t, err)
	require.Equal(t, actor, byMember.CreatedBy())

	_, err = batch.NewImported(id, pid, tid, actor, operator, testOrigin(), spec, fixedNow)
	require.ErrorIs(t, err, batch.ErrInvalid, "two authors")
	_, err = batch.NewImported(id, pid, tid, "", uuid.Nil, testOrigin(), spec, fixedNow)
	require.ErrorIs(t, err, batch.ErrInvalid, "no author")
}

func TestFill_BatchRecordsAFilledEventNamingTheFields(t *testing.T) {
	t.Parallel()
	b := importedBatch(t, batch.ImportSpec{BatchNumber: "NB24"})
	_ = b.PullEvents()
	_, _, _, filler := freshIDs(t)
	_, exp := farFutureDates()
	later := fixedNow.Add(1)
	require.ErrorIs(t, b.Fill("", batch.Fill{ExpiryDate: &exp}, later), batch.ErrInvalid)
	require.NoError(t, b.Fill(filler, batch.Fill{ExpiryDate: &exp, MRPPaise: ptr(int64(5000))}, later))
	evs := b.PullEvents()
	require.Len(t, evs, 1)
	ev, ok := evs[0].(batch.FilledEvent)
	require.True(t, ok, "got %T", evs[0])
	require.Equal(t, batch.FilledEvent{
		BatchID: b.ID(), ProductID: b.ProductID(), TenantID: b.TenantID(), ActorID: filler,
		Fields: []string{"expiry_date", "mrp"}, At: later,
	}, ev)
	require.NoError(t, b.Fill(filler, batch.Fill{ExpiryDate: &exp}, later))
	require.Empty(t, b.PullEvents(), "a fill that changes nothing records nothing")
}

// A batch made by hand (or by a goods receipt) records its creator too (H1: every row has exactly
// one author).
func TestNew_RecordsTheCreator(t *testing.T) {
	t.Parallel()
	bid, pid, tid, actor := freshIDs(t)
	b, err := batch.New(bid, pid, tid, actor, validBatchSpec(), fixedNow)
	require.NoError(t, err)
	require.Equal(t, actor, b.CreatedBy())
	require.Equal(t, uuid.Nil, b.OperatorPersonID())
}

// A dropped value holding U+0000 is invalid_characters and never quoted (completeness.DroppedNote).
func TestNormaliseImport_ANULIsNeverQuoted(t *testing.T) {
	t.Parallel()
	_, notes := batch.NormaliseImport(batch.ImportSpec{BatchNumber: "NB24", ManufacturerName: "Aster\x00", SupplierID: "S\x001"})
	require.Equal(t, []completeness.Note{{Field: "manufacturer_name", Code: "invalid_characters"}, {Field: "supplier_id", Code: "invalid_characters"}}, notes)
}

func TestBatch_NewAndNewImportedRecordRegistered(t *testing.T) {
	t.Parallel()
	bid, pid, tid, actor := freshIDs(t)
	mfg, exp := farFutureDates()

	manual, err := batch.New(bid, pid, tid, actor, batch.Spec{
		BatchNumber: "LOT-1", ManufactureDate: mfg, ExpiryDate: exp, ManufacturerName: "Acme", ManufacturingLicenceNumber: "ML-1", MRPPaise: 100, PurchasePricePaise: 50,
	}, fixedNow)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	evs := manual.PullEvents()
	reg, ok := evs[0].(batch.Registered)
	if len(evs) != 1 || !ok || reg.Source != batch.SourceManual || reg.BatchID != bid || reg.ProductID != pid || reg.ActorID != actor {
		t.Fatalf("manual events: %#v", evs)
	}

	origin := testOrigin()
	imported, err := batch.NewImported(bid, pid, tid, actor, uuid.Nil, origin, batch.ImportSpec{BatchNumber: "LOT-2"}, fixedNow)
	if err != nil {
		t.Fatalf("NewImported: %v", err)
	}
	if err := imported.ApplyMovement(batch.MovementInbound, 30, fixedNow, fixedNow); err != nil {
		t.Fatalf("opening stock: %v", err)
	}
	evs = imported.PullEvents()
	reg, ok = evs[0].(batch.Registered)
	if len(evs) != 1 || !ok || reg.Source != batch.SourceImport || reg.Origin != origin {
		t.Fatalf("imported events: %#v", evs)
	}
	if reg.OpeningQty != 30 {
		t.Fatalf("opening qty is the stock the batch is saved with: %d", reg.OpeningQty)
	}
}

func TestNewImported_RefusesABatchWithoutAnOrigin(t *testing.T) {
	t.Parallel()
	bid, pid, tid, actor := freshIDs(t)
	_, err := batch.NewImported(bid, pid, tid, actor, uuid.Nil, bulkimport.Origin{}, batch.ImportSpec{BatchNumber: "LOT-2"}, fixedNow)
	if !errors.Is(err, batch.ErrInvalid) {
		t.Fatalf("err: %v", err)
	}
}

const supplierUUID = "00000000-0000-0000-0000-0000000000a1"

var acme = batch.MakerFacts{Link: batch.MakerLanded, SupplierID: supplierUUID, Name: "Acme Labs", MfgLicence: "ML-77"}

func waitingBatch(t *testing.T, spec batch.ImportSpec) *batch.Batch {
	t.Helper()
	spec.BatchNumber, spec.PendingMakerKey = "NB1", "SUP-1"
	b := importedBatch(t, spec)
	_ = b.PullEvents()
	return b
}

func TestLinkMaker_SetsWhatTheImportWouldHaveSetWithTheSupplierPresent(t *testing.T) {
	t.Parallel()
	b := waitingBatch(t, batch.ImportSpec{})
	before := b.Version()
	_, _, _, by := freshIDs(t)
	changed, err := b.LinkMaker("SUP-1", acme, by, fixedNow)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, supplierUUID, b.SupplierID())
	require.Equal(t, "Acme Labs", b.ManufacturerName())
	require.Equal(t, "ML-77", b.ManufacturingLicenceNumber())
	require.Empty(t, b.PendingMakerKey())
	require.Equal(t, before+1, b.Version(), "a write bumps the version")
	require.NotContains(t, completeness.Fields(b.MissingFields()), "manufacturer_name")
	require.NotContains(t, completeness.Fields(b.MissingFields()), "manufacturing_licence_number")
	evs := b.PullEvents()
	require.Len(t, evs, 1)
	ev := evs[0].(batch.FilledEvent)
	require.Equal(t, by, ev.ActorID)
	require.Contains(t, ev.Fields, batch.FieldManufacturerName)
}

func TestLinkMaker_KeepsAPrintedNameAndLicenceBesideAnotherMaker(t *testing.T) {
	t.Parallel()
	b := waitingBatch(t, batch.ImportSpec{ManufacturerName: "Other Pharma"})
	changed, err := b.LinkMaker("SUP-1", acme, "", fixedNow)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, supplierUUID, b.SupplierID(), "the supplier links, as at import")
	require.Equal(t, "Other Pharma", b.ManufacturerName(), "a printed name stands")
	require.Empty(t, b.ManufacturingLicenceNumber(), "a licence never lands beside another maker's name")
}

func TestLinkMaker_TakesTheLicenceBesideTheSameNameIgnoringCase(t *testing.T) {
	t.Parallel()
	b := waitingBatch(t, batch.ImportSpec{ManufacturerName: "ACME labs"})
	_, err := b.LinkMaker("SUP-1", acme, "", fixedNow)
	require.NoError(t, err)
	require.Equal(t, "ML-77", b.ManufacturingLicenceNumber())
}

func TestLinkMaker_IsIdempotentAndAWrongKeyIsANoOp(t *testing.T) {
	t.Parallel()
	b := waitingBatch(t, batch.ImportSpec{})
	changed, err := b.LinkMaker("SUP-2", acme, "", fixedNow)
	require.NoError(t, err)
	require.False(t, changed)
	require.Empty(t, b.SupplierID())
	_, err = b.LinkMaker("SUP-1", acme, "", fixedNow)
	require.NoError(t, err)
	_ = b.PullEvents()
	v := b.Version()
	changed, err = b.LinkMaker("SUP-1", acme, "", fixedNow)
	require.NoError(t, err)
	require.False(t, changed)
	require.Equal(t, v, b.Version())
	require.Empty(t, b.PullEvents())
}

func TestLinkMaker_NeverOverwritesAMakerAPersonFilled(t *testing.T) {
	t.Parallel()
	b := waitingBatch(t, batch.ImportSpec{})
	_, _, _, by := freshIDs(t)
	require.NoError(t, b.Fill(by, batch.Fill{ManufacturerName: ptr("By Hand Pharma")}, fixedNow))
	require.Empty(t, b.PendingMakerKey(), "a person naming the maker ends the wait")
	changed, err := b.LinkMaker("SUP-1", acme, "", fixedNow)
	require.NoError(t, err)
	require.False(t, changed)
	require.Equal(t, "By Hand Pharma", b.ManufacturerName())
	require.Empty(t, b.SupplierID())
}

func TestLinkMaker_AFillOfAnotherFieldKeepsTheWait(t *testing.T) {
	t.Parallel()
	b := waitingBatch(t, batch.ImportSpec{})
	_, _, _, by := freshIDs(t)
	require.NoError(t, b.Fill(by, batch.Fill{MRPPaise: ptr(int64(1000))}, fixedNow))
	require.Equal(t, "SUP-1", b.PendingMakerKey())
}

func TestLinkMaker_RefusesANameTooLongAndChangesNothing(t *testing.T) {
	t.Parallel()
	b := waitingBatch(t, batch.ImportSpec{})
	long := batch.MakerFacts{Link: batch.MakerLanded, SupplierID: supplierUUID, Name: strings.Repeat("a", batch.ManufacturerNameMaxLen+1)}
	_, err := b.LinkMaker("SUP-1", long, "", fixedNow)
	require.ErrorIs(t, err, batch.ErrInvalid)
	require.Equal(t, "SUP-1", b.PendingMakerKey())
	require.Empty(t, b.SupplierID())
}

func TestNormaliseImport_ABatchKeepsTheKeyItWaitsOn(t *testing.T) {
	t.Parallel()
	spec, notes := batch.NormaliseImport(batch.ImportSpec{BatchNumber: "B", PendingMakerKey: " S1 "})
	require.Equal(t, "S1", spec.PendingMakerKey)
	require.Empty(t, notes)
	spec, notes = batch.NormaliseImport(batch.ImportSpec{BatchNumber: "B", PendingMakerKey: strings.Repeat("k", 201)})
	require.Empty(t, spec.PendingMakerKey)
	require.Empty(t, notes)
}

// A licence filled by hand does not name the maker: the wait stays, and when the supplier lands the batch
// gets the supplier and the name, and keeps the licence the person typed.
func TestLinkMaker_ALicenceFilledByHandKeepsTheWaitAndTheLicence(t *testing.T) {
	t.Parallel()
	b := waitingBatch(t, batch.ImportSpec{})
	_, _, _, by := freshIDs(t)
	require.NoError(t, b.Fill(by, batch.Fill{ManufacturingLicenceNumber: ptr("ML-HAND")}, fixedNow))
	require.Equal(t, "SUP-1", b.PendingMakerKey(), "only a name ends the wait")
	changed, err := b.LinkMaker("SUP-1", acme, "", fixedNow)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, supplierUUID, b.SupplierID())
	require.Equal(t, "Acme Labs", b.ManufacturerName())
	require.Equal(t, "ML-HAND", b.ManufacturingLicenceNumber(), "the licence a person typed stands")
	require.Empty(t, b.PendingMakerKey())
}
