package receiving_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/receiving"
)

var now = time.Date(2027, 2, 10, 9, 0, 0, 0, time.UTC)

func window() batch.SaleWindow { return batch.SaleWindowFrom(commercepolicy.Default(), now) }

func spec(printed batch.ImportSpec) batch.ReceiptSpec {
	ref := "GRN-1"
	return batch.ReceiptSpec{
		BatchID: batch.ID(uuid.NewString()), MovementID: uuid.NewString(), ProductID: product.ID(uuid.NewString()),
		TenantID: "00000000-0000-0000-0000-0000000000aa", Actor: "00000000-0000-0000-0000-0000000000bb",
		Origin: bulkimport.Origin{ImportID: uuid.New(), SourceKey: "k"}, Printed: printed, Reason: "Opening stock", SourceReference: &ref, At: now,
	}
}

func printed(expiry, mfg time.Time) batch.ImportSpec {
	mrp, cost := int64(1000), int64(700)
	return batch.ImportSpec{
		BatchNumber: "B-1", ExpiryDate: expiry, ManufactureDate: mfg, ManufacturerName: "Acme",
		ManufacturingLicenceNumber: "ML-1", MRPPaise: &mrp, PurchasePricePaise: &cost,
	}
}

var (
	liveExpiry    = time.Date(2028, 6, 30, 0, 0, 0, 0, time.UTC)
	expiredExpiry = time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
	tomorrow      = time.Date(2027, 2, 12, 0, 0, 0, 0, time.UTC)
)

func TestReceive_StrictTakesTheStockAndLedgersIt(t *testing.T) {
	t.Parallel()
	b, mv, notes, err := receiving.Receive(spec(printed(liveExpiry, time.Time{})), 40, window(), product.Strict)
	require.NoError(t, err)
	require.Empty(t, notes)
	require.Equal(t, int64(40), b.QuantityOnHand())
	require.NotNil(t, mv)
	require.Equal(t, int64(40), mv.QuantityOnHandAfter())
}

func TestReceive_StrictRefusesAnExpiredBatch(t *testing.T) {
	t.Parallel()
	_, _, _, err := receiving.Receive(spec(printed(expiredExpiry, time.Time{})), 10, window(), product.Strict)
	require.ErrorIs(t, err, batch.ErrExpired)
}

func TestReceive_LenientTakesNoStockForAnExpiredBatch(t *testing.T) {
	t.Parallel()
	s := spec(printed(expiredExpiry, time.Time{}))
	s.Actor = "00000000-0000-0000-0000-0000000000bb"
	b, mv, notes, err := receiving.Receive(s, 10, window(), product.Lenient)
	require.NoError(t, err)
	require.Nil(t, mv)
	require.Zero(t, b.QuantityOnHand())
	require.Equal(t, []completeness.Note{{Field: "opening_stock", Code: receiving.NoteExpiredNoStock, Original: "10"}}, notes)
}

func TestReceive_LenientZeroesNegativeStockWithANote(t *testing.T) {
	t.Parallel()
	b, mv, notes, err := receiving.Receive(spec(printed(liveExpiry, time.Time{})), -5, window(), product.Lenient)
	require.NoError(t, err)
	require.Nil(t, mv)
	require.Zero(t, b.QuantityOnHand())
	require.Equal(t, []completeness.Note{{Field: "opening_stock", Code: receiving.NoteNegativeStockZeroed, Original: "-5"}}, notes)
}

func TestReceive_StrictRefusesAFutureManufactureDate(t *testing.T) {
	t.Parallel()
	_, _, _, err := receiving.Receive(spec(printed(liveExpiry, tomorrow)), 10, window(), product.Strict)
	require.ErrorIs(t, err, batch.ErrManufactureDateInFuture)
}

func TestReceive_LenientDropsAFutureManufactureDateWithANote(t *testing.T) {
	t.Parallel()
	b, mv, notes, err := receiving.Receive(spec(printed(liveExpiry, tomorrow)), 10, window(), product.Lenient)
	require.NoError(t, err)
	require.NotNil(t, mv)
	require.True(t, b.ManufactureDate().IsZero())
	require.Equal(t, []completeness.Note{{Field: "manufacture_date", Code: receiving.NoteInFuture, Original: "2027-02-12"}}, notes)
}

func TestReceive_LenientLandsAnIncompleteBatchAndStrictRefusesIt(t *testing.T) {
	t.Parallel()
	bare := batch.ImportSpec{BatchNumber: "B-2"}
	b, _, _, err := receiving.Receive(spec(bare), 0, window(), product.Lenient)
	require.NoError(t, err)
	require.NotEmpty(t, b.MissingFields())
	_, _, _, err = receiving.Receive(spec(bare), 0, window(), product.Strict)
	require.ErrorIs(t, err, batch.ErrInvalid)
}

func TestReceive_RefusesWhatItCannotJudge(t *testing.T) {
	t.Parallel()
	_, _, _, err := receiving.Receive(spec(printed(liveExpiry, time.Time{})), -1, window(), product.Strict)
	require.ErrorIs(t, err, receiving.ErrInvalid)
	noID := spec(printed(liveExpiry, time.Time{}))
	noID.MovementID = ""
	_, _, _, err = receiving.Receive(noID, 5, window(), product.Strict)
	require.ErrorIs(t, err, receiving.ErrInvalid)
}
