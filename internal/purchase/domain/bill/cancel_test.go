package bill_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
)

func posted(t *testing.T, lines ...bill.LineInput) *bill.Bill {
	t.Helper()
	if len(lines) == 0 {
		lines = []bill.LineInput{line(5000, 5000)}
	}
	b, err := bill.New(input(unregistered, 500000*int64(len(lines)), lines...))
	require.NoError(t, err)
	b.PullEvents()
	return b
}

func TestBill_Cancel_OnlyWithoutSettlements(t *testing.T) {
	t.Parallel()
	by := membership.ID(ids.NewV7().String())

	paid := posted(t)
	require.NoError(t, paid.ApplyPayment(100, now))
	require.ErrorIs(t, paid.Cancel("wrong supplier", by, now), bill.ErrHasSettlements)

	debited := posted(t)
	require.NoError(t, debited.ApplyDebit(100, now))
	require.ErrorIs(t, debited.Cancel("wrong supplier", by, now), bill.ErrHasSettlements)

	blank := posted(t)
	require.ErrorIs(t, blank.Cancel("  ", by, now), bill.ErrInvalid)
	require.Equal(t, bill.StatusLive, blank.Status())

	first, second := line(5000, 5000), line(5000, 5000)
	second.GRNID, second.GRNLineNo = first.GRNID, 2
	other := line(5000, 5000)
	b := posted(t, first, second, other)
	before := b.Version()
	require.NoError(t, b.Cancel(" wrong supplier ", by, now))
	require.Equal(t, bill.StatusCancelled, b.Status())
	require.Zero(t, b.Outstanding())
	require.Equal(t, before+1, b.Version())
	require.Equal(t, bill.Cancellation{Reason: "wrong supplier", By: by, At: now}, b.Cancellation())

	events := b.PullEvents()
	require.Len(t, events, 1)
	ev, ok := events[0].(bill.Cancelled)
	require.True(t, ok)
	require.Equal(t, "wrong supplier", ev.Reason)
	require.Equal(t, "INV/0042", ev.InvoiceNo)
	require.Equal(t, []bill.ReceiptRelease{
		{ReceiptID: first.GRNID, Lines: []bill.ReleasedQty{{LineNo: 1, Qty: 100}, {LineNo: 2, Qty: 100}}},
		{ReceiptID: other.GRNID, Lines: []bill.ReleasedQty{{LineNo: 1, Qty: 100}}},
	}, ev.Receipts)
}

func TestBill_Cancel_Twice(t *testing.T) {
	t.Parallel()
	by := membership.ID(ids.NewV7().String())
	b := posted(t)
	require.NoError(t, b.Cancel("wrong supplier", by, now))
	require.ErrorIs(t, b.Cancel("again", by, now), bill.ErrAlreadyCancelled)
}

func TestBill_ApplyPaymentOnCancelledBill(t *testing.T) {
	t.Parallel()
	by := membership.ID(ids.NewV7().String())
	b := posted(t)
	require.NoError(t, b.Cancel("wrong supplier", by, now))
	require.ErrorIs(t, b.ApplyPayment(1, now), bill.ErrCancelled)
	require.ErrorIs(t, b.ApplyDebit(1, now), bill.ErrCancelled)

	held := line(9000, 5000)
	h, err := bill.New(input(unregistered, 900000, held))
	require.NoError(t, err)
	require.NoError(t, h.Cancel("wrong rate", by, now))
	require.ErrorIs(t, h.ApplyPayment(1, now), bill.ErrCancelled)
	require.ErrorIs(t, h.AcceptVariance(by, now), bill.ErrCancelled)
}
