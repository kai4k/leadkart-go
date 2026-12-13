package batch_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
)

// MARG's "no batch" row (owner, 2026-12-14): an imported batch without a batch number lands incomplete
// with its stock, and nothing of it is reserved or sold until a person sets the number (it is printed on
// every pharma invoice).
func TestImport_BatchWithoutANumberLandsIncompleteAndCannotBeSold(t *testing.T) {
	t.Parallel()
	_, exp := farFutureDates()
	b := importedBatch(t, batch.ImportSpec{ExpiryDate: exp, MRPPaise: ptr(int64(5000))})
	require.Empty(t, b.BatchNumber())
	require.False(t, b.HasBatchNumber())
	gaps := b.MissingFields()
	require.Equal(t, "batch_number", gaps[0].Field, "the batch number is the first gap")
	require.Equal(t, []completeness.Action{completeness.ActionSelling, completeness.ActionInvoicing}, gaps[0].Blocks)

	require.NoError(t, b.ApplyMovement(batch.MovementInbound, 10, fixedNow, fixedNow), "its stock counts")
	require.ErrorIs(t, b.ApplyMovement(batch.MovementReservation, 1, fixedNow, fixedNow), batch.ErrBatchNumberMissing)
	require.ErrorIs(t, b.ApplyMovement(batch.MovementOutbound, 1, fixedNow, fixedNow), batch.ErrBatchNumberMissing)
	require.NoError(t, b.ApplyMovement(batch.MovementAdjustment, -1, fixedNow, fixedNow), "a count correction is allowed")
	require.NoError(t, b.ApplyMovement(batch.MovementQuarantine, 2, fixedNow, fixedNow), "it may be set apart")
	require.NoError(t, b.ApplyMovement(batch.MovementWriteOff, 1, fixedNow, fixedNow))
	require.Equal(t, int64(8), b.QuantityOnHand())
}

func TestFill_BatchNumberIsFillOnly(t *testing.T) {
	t.Parallel()
	_, _, _, filler := freshIDs(t)
	_, exp := farFutureDates()
	b := importedBatch(t, batch.ImportSpec{ExpiryDate: exp, MRPPaise: ptr(int64(5000))})
	require.NoError(t, b.ApplyMovement(batch.MovementInbound, 10, fixedNow, fixedNow))
	_ = b.PullEvents()

	require.ErrorIs(t, b.Fill(filler, batch.Fill{BatchNumber: ptr("  ")}, fixedNow), batch.ErrInvalid, "a fill never clears")
	require.ErrorIs(t, b.Fill(filler, batch.Fill{BatchNumber: ptr(strings.Repeat("n", 101))}, fixedNow), batch.ErrInvalid)
	require.ErrorIs(t, b.Fill(filler, batch.Fill{BatchNumber: ptr("NB\x0024")}, fixedNow), batch.ErrInvalid)
	require.False(t, b.HasBatchNumber(), "a refused fill changes nothing")

	later := fixedNow.Add(1)
	require.NoError(t, b.Fill(filler, batch.Fill{BatchNumber: ptr(" NB24 ")}, later))
	require.Equal(t, "NB24", b.BatchNumber())
	require.NotContains(t, completeness.Fields(b.MissingFields()), "batch_number")
	evs := b.PullEvents()
	require.Len(t, evs, 1)
	ev, ok := evs[0].(batch.FilledEvent)
	require.True(t, ok)
	require.Equal(t, []string{"batch_number"}, ev.Fields)
	require.NoError(t, b.ApplyMovement(batch.MovementReservation, 1, later, fixedNow), "with its number it can be reserved")

	require.NoError(t, b.Fill(filler, batch.Fill{BatchNumber: ptr("NB24")}, later), "the same number is no change")
	var set *completeness.AlreadySetError
	require.ErrorAs(t, b.Fill(filler, batch.Fill{BatchNumber: ptr("NB25")}, later), &set)
	require.Equal(t, []string{"batch_number"}, set.Fields)
}

func TestNew_BatchMadeByHandStillNeedsItsNumber(t *testing.T) {
	t.Parallel()
	bid, pid, tid, actor := freshIDs(t)
	spec := validBatchSpec()
	spec.BatchNumber = " "
	_, err := batch.New(bid, pid, tid, actor, spec, fixedNow)
	require.ErrorIs(t, err, batch.ErrInvalid)
	_, err = batch.NewImported(bid, pid, tid, actor, uuid.Nil, testOrigin(), batch.ImportSpec{BatchNumber: strings.Repeat("n", 101)}, fixedNow)
	require.ErrorIs(t, err, batch.ErrInvalid, "a number over 100 characters is a wrong value, never a missing one")
}

// A batch without its number is named by the import source key it landed under (MARG's
// <item>|<batch>|<expiry>|<mrp>), so a refusal still tells a person which batch to open.
func TestBatch_NameIsTheNumberElseTheSourceKey(t *testing.T) {
	t.Parallel()
	id, pid, tid, actor := freshIDs(t)
	origin := testOrigin()
	origin.SourceKey = "ITEM-1||2027-03|50.00"
	numberless, err := batch.NewImported(id, pid, tid, actor, uuid.Nil, origin, batch.ImportSpec{}, fixedNow)
	require.NoError(t, err)
	require.Equal(t, "ITEM-1||2027-03|50.00", numberless.Name())
	require.Equal(t, "NB24", importedBatch(t, batch.ImportSpec{BatchNumber: "NB24"}).Name())
}
