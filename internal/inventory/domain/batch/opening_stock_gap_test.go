package batch_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
)

// A fractional opening stock (MARG's 196.9 strips) is never rounded (owner 2026-12-14, review I-1): the
// batch lands with no stock and the gap opening_stock, which keeps the value as imported, until the
// stock is counted in. Any movement on the batch is that count and ends the gap; the gap blocks nothing
// (a batch with no stock has nothing to sell).
func TestImport_AFractionalOpeningStockIsAGapUntilAnyMovement(t *testing.T) {
	t.Parallel()
	_, exp := farFutureDates()
	spec := batch.ImportSpec{BatchNumber: "B1", ExpiryDate: exp, MRPPaise: ptr(int64(5000)), PurchasePricePaise: ptr(int64(4000)),
		ManufacturerName: "Maker", ManufacturingLicenceNumber: "ML-1", OpeningStockPending: " 196.9 "}
	for _, tc := range []struct {
		name     string
		movement batch.MovementType
		qty      int64
	}{
		{"an inbound", batch.MovementInbound, 196},
		{"an adjustment", batch.MovementAdjustment, 197},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := importedBatch(t, spec)
			require.Equal(t, "196.9", b.OpeningStockPending())
			require.Equal(t, []completeness.Gap{completeness.GapOf(completeness.KindBatch, batch.FieldOpeningStock)}, b.MissingFields(),
				"the only gap, and it blocks nothing")
			require.Empty(t, b.MissingFields()[0].Blocks)
			require.Zero(t, b.QuantityOnHand(), "never rounded")

			require.NoError(t, b.ApplyMovement(tc.movement, tc.qty, fixedNow, fixedNow))
			require.Empty(t, b.OpeningStockPending())
			require.Empty(t, b.MissingFields())
		})
	}
}

func TestImport_AFailedMovementKeepsTheOpeningStockGap(t *testing.T) {
	t.Parallel()
	_, exp := farFutureDates()
	b := importedBatch(t, batch.ImportSpec{BatchNumber: "B1", ExpiryDate: exp, OpeningStockPending: "2.5"})
	require.Error(t, b.ApplyMovement(batch.MovementAdjustment, -1, fixedNow, fixedNow), "below zero")
	require.Equal(t, "2.5", b.OpeningStockPending())
}

func TestImport_OpeningStockPendingIsBounded(t *testing.T) {
	t.Parallel()
	_, exp := farFutureDates()
	id, pid, tid, actor := freshIDs(t)
	_, err := batch.NewImported(id, pid, tid, actor, uuid.Nil, testOrigin(),
		batch.ImportSpec{BatchNumber: "B1", ExpiryDate: exp, OpeningStockPending: strings.Repeat("9", batch.OpeningStockPendingMaxLen+1)}, fixedNow)
	require.ErrorIs(t, err, batch.ErrInvalid)
	b := importedBatch(t, batch.ImportSpec{BatchNumber: "B1", ExpiryDate: exp, OpeningStockPending: "   "})
	require.Empty(t, b.OpeningStockPending(), "blank is no gap")
	require.NotContains(t, completeness.Fields(b.MissingFields()), batch.FieldOpeningStock)
}
