package goodsreceipt_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
)

func carton() goodsreceipt.LineInput {
	return goodsreceipt.LineInput{Kind: goodsreceipt.LineMaterial, ItemID: ids.NewV7().String(), ReceivedQty: 500, RatePaise: 200}
}

// A receipt is Pending exactly when a product line takes units in (Inventory must say yes); otherwise it is
// Received at once: materials only, or every product unit rejected (design X4E §3).
func TestGoodsReceipt_StatusFollowsTheLines(t *testing.T) {
	t.Parallel()
	rejected := medicine()
	rejected.ReceivedQty, rejected.FreeQty = 0, 0
	freeOnly := medicine()
	freeOnly.ReceivedQty, freeOnly.RejectedQty = 0, 0
	for name, tc := range map[string]struct {
		lines []goodsreceipt.LineInput
		want  goodsreceipt.Status
	}{
		"a medicine taking units":       {[]goodsreceipt.LineInput{medicine()}, goodsreceipt.StatusPending},
		"a medicine and a material":     {[]goodsreceipt.LineInput{carton(), medicine()}, goodsreceipt.StatusPending},
		"free units only still come in": {[]goodsreceipt.LineInput{freeOnly}, goodsreceipt.StatusPending},
		"materials only":                {[]goodsreceipt.LineInput{carton()}, goodsreceipt.StatusReceived},
		"every medicine unit rejected":  {[]goodsreceipt.LineInput{rejected}, goodsreceipt.StatusReceived},
	} {
		in := input(tc.lines...)
		// a receipt without an order names no order line, whichever the kind
		g, err := goodsreceipt.New(in)
		require.NoError(t, err, name)
		require.Equal(t, tc.want, g.Status(), name)
		evs := g.PullEvents()
		require.Len(t, evs, 1, name)
		if tc.want == goodsreceipt.StatusPending {
			rec, ok := evs[0].(goodsreceipt.Recorded)
			require.True(t, ok, name)
			require.NotEmpty(t, rec.Lines, name)
			for _, l := range rec.Lines {
				require.Positive(t, l.Quantity, "%s: only a line that takes units is asked of Inventory", name)
			}
		} else {
			require.IsType(t, goodsreceipt.Received{}, evs[0], name)
		}
	}
}

func TestGoodsReceipt_RecordedCarriesTheProductLinesAsInventoryTakesThem(t *testing.T) {
	t.Parallel()
	m := medicine()
	m.ManufacturerName, m.ManufacturingLicenceNumber = "Sun Remedies", "MFG/KA/123"
	g, err := goodsreceipt.New(input(carton(), m))
	require.NoError(t, err)
	rec := g.PullEvents()[0].(goodsreceipt.Recorded)
	require.Len(t, rec.Lines, 1, "the material line is not asked of Inventory")
	l := rec.Lines[0]
	require.Equal(t, 2, l.LineNo)
	require.EqualValues(t, 125, l.Quantity, "accepted plus free, never the rejected")
	require.EqualValues(t, 4000, l.LandedRatePaise)
	require.Equal(t, "Sun Remedies", l.ManufacturerName)
	require.Equal(t, "MFG/KA/123", l.ManufacturingLicenceNumber)
	require.Equal(t, g.CreatedBy(), rec.RecordedBy)
	require.EqualValues(t, 1, rec.NumberSeq)
}

func pending(t *testing.T) *goodsreceipt.GoodsReceipt {
	t.Helper()
	g, err := goodsreceipt.New(input(carton(), medicine()))
	require.NoError(t, err)
	g.PullEvents()
	return g
}

func TestGoodsReceipt_ConfirmAndFailOnlyFromPending(t *testing.T) {
	t.Parallel()
	batch := ids.NewV7().String()
	confirm := []goodsreceipt.BatchOfLine{{LineNo: 2, BatchID: batch}}
	failure := goodsreceipt.Failure{Code: goodsreceipt.FailureBatchMismatch, LineNo: 2}

	t.Run("confirm attaches the batches and receives", func(t *testing.T) {
		t.Parallel()
		g := pending(t)
		require.NoError(t, g.Confirm(confirm, now))
		require.Equal(t, goodsreceipt.StatusReceived, g.Status())
		require.Equal(t, batch, g.Lines()[1].BatchID)
		require.IsType(t, goodsreceipt.Received{}, g.PullEvents()[0])
		require.ErrorIs(t, g.Confirm(confirm, now), goodsreceipt.ErrNotPending)
		require.ErrorIs(t, g.Fail(failure, now), goodsreceipt.ErrNotPending, "a received receipt never fails")
		require.ErrorIs(t, g.Resend(now), goodsreceipt.ErrNotPending)
	})
	t.Run("confirm refuses a batch for a line that takes no units", func(t *testing.T) {
		t.Parallel()
		g := pending(t)
		require.ErrorIs(t, g.Confirm([]goodsreceipt.BatchOfLine{{LineNo: 1, BatchID: batch}}, now), goodsreceipt.ErrInvalid)
		require.ErrorIs(t, g.Confirm(nil, now), goodsreceipt.ErrInvalid, "a line taking units needs its batch")
		require.Equal(t, goodsreceipt.StatusPending, g.Status(), "a refused confirmation changes nothing")
		require.Empty(t, g.PullEvents())
	})
	t.Run("fail keeps the number, records the reason and has nothing to bill", func(t *testing.T) {
		t.Parallel()
		g := pending(t)
		require.NoError(t, g.Fail(goodsreceipt.Failure{Code: goodsreceipt.FailureInvalidBatch, LineNo: 2, Field: "manufacturer_name", FieldCode: "required"}, now))
		require.Equal(t, goodsreceipt.StatusFailed, g.Status())
		require.Equal(t, goodsreceipt.Failure{Code: goodsreceipt.FailureInvalidBatch, LineNo: 2, Field: "manufacturer_name", FieldCode: "required"}, g.Failure())
		require.Equal(t, now.UTC(), g.FailedAt())
		require.Equal(t, goodsreceipt.NothingToBill, g.Billing())
		require.EqualValues(t, 1, g.NumberSeq())
		f, ok := g.PullEvents()[0].(goodsreceipt.Failed)
		require.True(t, ok)
		require.Equal(t, g.CreatedBy(), f.RequestedBy)
		require.ErrorIs(t, g.Fail(failure, now), goodsreceipt.ErrNotPending)
		require.ErrorIs(t, g.Confirm(confirm, now), goodsreceipt.ErrNotPending, "a failed receipt is final")
		require.ErrorIs(t, g.Resend(now), goodsreceipt.ErrNotPending)
	})
	t.Run("fail refuses a code outside the closed list", func(t *testing.T) {
		t.Parallel()
		g := pending(t)
		require.ErrorIs(t, g.Fail(goodsreceipt.Failure{Code: "whatever", LineNo: 2}, now), goodsreceipt.ErrInvalid)
		require.Equal(t, goodsreceipt.StatusPending, g.Status())
	})
	t.Run("resend asks again with the same request and restarts the stall clock", func(t *testing.T) {
		t.Parallel()
		g := pending(t)
		first := g.PullEvents()
		require.Empty(t, first)
		later := now.Add(10 * time.Minute)
		require.True(t, g.Stalled(later, 5*time.Minute))
		require.False(t, g.Stalled(now.Add(time.Minute), 5*time.Minute))
		require.NoError(t, g.Resend(later))
		require.False(t, g.Stalled(later, 5*time.Minute))
		rec, ok := g.PullEvents()[0].(goodsreceipt.Recorded)
		require.True(t, ok)
		require.Len(t, rec.Lines, 1)
	})
}

// Only a received receipt is billable and only a received one lists as stock taken (the bill's guard).
func TestGoodsReceipt_OnlyReceivedIsNotStalled(t *testing.T) {
	t.Parallel()
	g, err := goodsreceipt.New(input(carton()))
	require.NoError(t, err)
	require.False(t, g.Stalled(now.Add(time.Hour), time.Minute))
}
