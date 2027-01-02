package debitnote_test

import (
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/stretchr/testify/require"
)

func issuedGoodsReturn(t *testing.T) *debitnote.DebitNote {
	t.Helper()
	d, err := debitnote.New(input(debitnote.ReasonExpired, goods()))
	require.NoError(t, err)
	require.NoError(t, d.Issue(now))
	d.PullEvents()
	return d
}

// P1: an issued note entered wrongly is cancelled; it keeps its number and lines and holds no credit, and a
// goods return says which units come back.
func TestCancel_IssuedGoodsReturn(t *testing.T) {
	t.Parallel()
	d := issuedGoodsReturn(t)
	by := memberid.ID(ids.NewV7().String())
	require.NoError(t, d.Cancel("wrong batch", by, now))
	require.Equal(t, debitnote.StatusCancelled, d.Status())
	require.Zero(t, d.UnappliedPaise())
	require.Equal(t, debitnote.Cancellation{At: now, Reason: "wrong batch", By: by}, d.Cancellation())
	events := d.PullEvents()
	require.Len(t, events, 1)
	e, ok := events[0].(debitnote.Cancelled)
	require.True(t, ok)
	require.Equal(t, []debitnote.Return{{BatchID: d.Lines()[0].BatchID, Quantity: 20}}, e.Returns)

	require.ErrorIs(t, d.Cancel("again", by, now), debitnote.ErrCancelled)
	require.ErrorIs(t, d.RecordCreditNote(creditNote("CN-1"), now), debitnote.ErrCancelled)
	require.Error(t, d.UseCredit(1, now))
	require.Error(t, d.RestoreCredit(1, now))
}

func TestCancel_Refusals(t *testing.T) {
	t.Parallel()
	by := memberid.ID(ids.NewV7().String())
	pending, err := debitnote.New(input(debitnote.ReasonExpired, goods()))
	require.NoError(t, err)
	require.ErrorIs(t, pending.Cancel("x", by, now), debitnote.ErrNotIssued, "a pending note is abandoned")

	used := issuedGoodsReturn(t)
	require.NoError(t, used.UseCredit(1, now))
	require.ErrorIs(t, used.Cancel("x", by, now), debitnote.ErrCreditApplied)

	require.ErrorIs(t, issuedGoodsReturn(t).Cancel(" ", by, now), debitnote.ErrInvalid, "a reason is required")
	require.ErrorIs(t, issuedGoodsReturn(t).Cancel("x", "", now), debitnote.ErrInvalid, "an actor is required")
}
