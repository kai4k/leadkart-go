package debitnote_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
)

var now = time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)

func input(reason debitnote.Reason, lines ...debitnote.LineInput) debitnote.NewInput {
	return debitnote.NewInput{ID: debitnote.ID(ids.NewV7().String()), TenantID: tenant.ID(ids.NewV7().String()), NumberSeq: 1,
		Actor: membership.ID(ids.NewV7().String()), SupplierID: ids.NewV7().String(), Reason: reason, Lines: lines, Now: now}
}

func goods() debitnote.LineInput {
	return debitnote.LineInput{ProductID: ids.NewV7().String(), BatchID: ids.NewV7().String(), Qty: 20, RatePaise: 4000, GSTRateBps: 1200}
}

func TestExpiredNoteReturnsGoods(t *testing.T) {
	t.Parallel()
	d, err := debitnote.New(input(debitnote.ReasonExpired, goods()))
	require.NoError(t, err)
	// 20 x 40.00 = 800.00 + 12%
	require.EqualValues(t, 89600, d.Amount())
	require.True(t, d.Reason().ReturnsGoods())

	l := goods()
	l.BatchID = ""
	_, err = debitnote.New(input(debitnote.ReasonDamaged, l))
	require.ErrorIs(t, err, debitnote.ErrInvalid, "a goods return names its batch")
}

func TestRateDifferenceAndShortHaveNoStockLines(t *testing.T) {
	t.Parallel()
	diff := debitnote.LineInput{Description: "rate above the PO", Qty: 100, RatePaise: 50, GSTRateBps: 1200}
	d, err := debitnote.New(input(debitnote.ReasonRateDifference, diff))
	require.NoError(t, err)
	require.False(t, d.Reason().ReturnsGoods())
	require.EqualValues(t, 5600, d.Amount())

	_, err = debitnote.New(input(debitnote.ReasonRateDifference, goods()))
	require.ErrorIs(t, err, debitnote.ErrInvalid)
	_, err = debitnote.New(input(debitnote.ReasonShort, goods()))
	require.ErrorIs(t, err, debitnote.ErrInvalid)
}

func TestNew_Refusals(t *testing.T) {
	t.Parallel()
	_, err := debitnote.New(input("because"))
	require.ErrorIs(t, err, debitnote.ErrInvalid)
	_, err = debitnote.New(input(debitnote.ReasonExpired))
	require.ErrorIs(t, err, debitnote.ErrInvalid, "no lines")
	l := goods()
	l.Qty = 0
	_, err = debitnote.New(input(debitnote.ReasonExpired, l))
	require.ErrorIs(t, err, debitnote.ErrInvalid)
}

func TestRecordCreditNote(t *testing.T) {
	t.Parallel()
	d, err := debitnote.New(input(debitnote.ReasonExpired, goods()))
	require.NoError(t, err)
	d.PullEvents()
	require.ErrorIs(t, d.RecordCreditNote(" ", now), debitnote.ErrInvalid)
	require.NoError(t, d.RecordCreditNote("CN/22", now))
	require.Equal(t, "CN/22", d.SupplierCreditRef())
	require.Len(t, d.PullEvents(), 1)
}
