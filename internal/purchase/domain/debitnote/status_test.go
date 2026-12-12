package debitnote_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
)

// A goods return waits for Inventory to send the units back; the other reasons have no stock and are issued
// at once (design X4E §4).
func TestDebitNote_AGoodsReturnIsBornPending(t *testing.T) {
	t.Parallel()
	short := debitnote.LineInput{Description: "short supply", Qty: 10, RatePaise: 4000, GSTRateBps: 500, CGSTPaise: 100, SGSTPaise: 100}
	for name, tc := range map[string]struct {
		reason debitnote.Reason
		line   debitnote.LineInput
		want   debitnote.Status
	}{
		"expired":         {debitnote.ReasonExpired, goods(), debitnote.StatusPending},
		"damaged":         {debitnote.ReasonDamaged, goods(), debitnote.StatusPending},
		"short":           {debitnote.ReasonShort, short, debitnote.StatusIssued},
		"rate difference": {debitnote.ReasonRateDifference, short, debitnote.StatusIssued},
	} {
		d, err := debitnote.New(input(tc.reason, tc.line))
		require.NoError(t, err, name)
		require.Equal(t, tc.want, d.Status(), name)
		require.Len(t, d.PullEvents(), 1, name)
	}
}

func TestDebitNote_RecordedSumsTheReturnsPerBatchInIDOrder(t *testing.T) {
	t.Parallel()
	a, b := goods(), goods()
	a.BatchID, b.BatchID = "bbbbbbbb-bbbb-7bbb-8bbb-bbbbbbbbbbbb", "aaaaaaaa-aaaa-7aaa-8aaa-aaaaaaaaaaaa"
	again := a
	again.Qty = 5
	d, err := debitnote.New(input(debitnote.ReasonDamaged, a, b, again))
	require.NoError(t, err)
	rec, ok := d.PullEvents()[0].(debitnote.Recorded)
	require.True(t, ok)
	require.Equal(t, []debitnote.Return{{BatchID: b.BatchID, Quantity: 20}, {BatchID: a.BatchID, Quantity: 25}}, rec.Returns)
	require.Equal(t, d.CreatedBy(), rec.RecordedBy)
}

func pendingNote(t *testing.T) *debitnote.DebitNote {
	t.Helper()
	d, err := debitnote.New(input(debitnote.ReasonExpired, goods()))
	require.NoError(t, err)
	d.PullEvents()
	return d
}

func TestDebitNote_IssueAndFailOnlyFromPending(t *testing.T) {
	t.Parallel()
	t.Run("issue", func(t *testing.T) {
		t.Parallel()
		d := pendingNote(t)
		require.NoError(t, d.Issue(now))
		require.Equal(t, debitnote.StatusIssued, d.Status())
		require.ErrorIs(t, d.Issue(now), debitnote.ErrNotPending)
		require.ErrorIs(t, d.Fail(debitnote.Failure{Code: debitnote.FailureBatchNotFound}, now), debitnote.ErrNotPending, "an issued note never fails")
		require.ErrorIs(t, d.Resend(now), debitnote.ErrNotPending)
	})
	t.Run("fail keeps the number and the reason", func(t *testing.T) {
		t.Parallel()
		d := pendingNote(t)
		batch := d.Lines()[0].BatchID
		require.NoError(t, d.Fail(debitnote.Failure{Code: debitnote.FailureNotQuarantined, BatchID: batch}, now))
		require.Equal(t, debitnote.StatusFailed, d.Status())
		require.Equal(t, debitnote.Failure{Code: debitnote.FailureNotQuarantined, BatchID: batch}, d.Failure())
		require.Equal(t, now.UTC(), d.FailedAt())
		require.EqualValues(t, 1, d.NumberSeq())
		require.ErrorIs(t, d.Issue(now), debitnote.ErrNotPending, "a failed note is final")
		require.ErrorIs(t, d.Resend(now), debitnote.ErrNotPending)
		require.ErrorIs(t, d.RecordCreditNote("CN/1", now), debitnote.ErrFailed, "a failed note takes no supplier credit note")
	})
	t.Run("fail refuses a code outside the closed list", func(t *testing.T) {
		t.Parallel()
		d := pendingNote(t)
		require.ErrorIs(t, d.Fail(debitnote.Failure{Code: "whatever"}, now), debitnote.ErrInvalid)
		require.Equal(t, debitnote.StatusPending, d.Status())
	})
	t.Run("resend asks again and restarts the stall clock", func(t *testing.T) {
		t.Parallel()
		d := pendingNote(t)
		later := now.Add(10 * time.Minute)
		require.True(t, d.Stalled(later, 5*time.Minute))
		require.False(t, d.Stalled(now.Add(time.Minute), 5*time.Minute))
		require.NoError(t, d.Resend(later))
		require.False(t, d.Stalled(later, 5*time.Minute))
		_, ok := d.PullEvents()[0].(debitnote.Recorded)
		require.True(t, ok)
	})
	t.Run("an issued-at-once note is never stalled", func(t *testing.T) {
		t.Parallel()
		d, err := debitnote.New(input(debitnote.ReasonShort, debitnote.LineInput{Description: "x", Qty: 1, RatePaise: 100, GSTRateBps: 500, CGSTPaise: 1, SGSTPaise: 1}))
		require.NoError(t, err)
		require.False(t, d.Stalled(now.Add(time.Hour), time.Minute))
	})
}
