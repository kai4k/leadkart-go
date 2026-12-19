package batch_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
)

// A blank field is filled (Fill), never corrected: a correction naming one is refused whole.
func TestBatch_Correct_RefusesUnsetFields(t *testing.T) {
	t.Parallel()
	b := importedBatch(t, batch.ImportSpec{})
	_, _, _, actor := freshIDs(t)
	exp := time.Date(2028, 1, 31, 0, 0, 0, 0, time.UTC)
	mfg := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	text, mrp := "X", int64(100)
	b.PullEvents()

	err := b.Correct(actor, batch.Correction{
		BatchNumber: &text, ManufactureDate: &mfg, ExpiryDate: &exp, MRPPaise: &mrp,
		ManufacturerName: &text, ManufacturingLicenceNumber: &text,
	}, "typed wrong", fixedNow)

	require.ErrorIs(t, err, completeness.ErrNotSet)
	var unset *completeness.NotSetError
	require.ErrorAs(t, err, &unset)
	require.Equal(t, completeness.KindBatch, unset.Kind)
	require.ElementsMatch(t, []string{
		batch.FieldBatchNumber, batch.FieldManufactureDate, batch.FieldExpiryDate, batch.FieldMRP,
		batch.FieldManufacturerName, batch.FieldManufacturingLicenceNumber,
	}, unset.Fields)
	require.Empty(t, b.BatchNumber())
	require.Empty(t, b.PullEvents())
}
