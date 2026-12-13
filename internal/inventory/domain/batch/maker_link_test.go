package batch_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
)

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
