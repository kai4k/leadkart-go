package debitnote_test

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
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
	return debitnote.LineInput{ProductID: ids.NewV7().String(), BatchID: ids.NewV7().String(), Qty: 20, RatePaise: 4000, GSTRateBps: 500,
		CGSTPaise: 2000, SGSTPaise: 2000}
}

// PUR-I6: the note keeps its tax by head (the ITC reversal and GSTR need it); heads beyond 40% are refused,
// and so is a rate that is not a GST 2.0 slab.
func TestNoteKeepsItsTaxByHead(t *testing.T) {
	t.Parallel()
	d, err := debitnote.New(input(debitnote.ReasonExpired, goods()))
	require.NoError(t, err)
	cgst, sgst, igst := d.Heads()
	require.EqualValues(t, 2000, cgst)
	require.EqualValues(t, 2000, sgst)
	require.Zero(t, igst)
	require.EqualValues(t, 80000, d.Taxable())
	l := goods()
	l.IGSTPaise = 30000
	_, err = debitnote.New(input(debitnote.ReasonExpired, l))
	require.ErrorIs(t, err, debitnote.ErrInvalid)
	retired := goods()
	retired.GSTRateBps = 1200
	_, err = debitnote.New(input(debitnote.ReasonExpired, retired))
	require.ErrorIs(t, err, debitnote.ErrInvalid, "the retired 12%")
}

func TestExpiredNoteReturnsGoods(t *testing.T) {
	t.Parallel()
	d, err := debitnote.New(input(debitnote.ReasonExpired, goods()))
	require.NoError(t, err)
	// 20 x 40.00 = 800.00 + 5%
	require.EqualValues(t, 84000, d.Amount())
	require.True(t, d.Reason().ReturnsGoods())

	l := goods()
	l.BatchID = ""
	_, err = debitnote.New(input(debitnote.ReasonDamaged, l))
	require.ErrorIs(t, err, debitnote.ErrInvalid, "a goods return names its batch")
}

func TestRateDifferenceAndShortHaveNoStockLines(t *testing.T) {
	t.Parallel()
	diff := debitnote.LineInput{Description: "rate above the PO", Qty: 100, RatePaise: 50, GSTRateBps: 500, CGSTPaise: 125, SGSTPaise: 125}
	d, err := debitnote.New(input(debitnote.ReasonRateDifference, diff))
	require.NoError(t, err)
	require.False(t, d.Reason().ReturnsGoods())
	require.EqualValues(t, 5250, d.Amount())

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
	require.EqualValues(t, 1, d.Version())
	// PUR-M11: the same number again is a no-op; another number never overwrites it silently
	require.NoError(t, d.RecordCreditNote("CN/22", now))
	require.Empty(t, d.PullEvents())
	require.ErrorIs(t, d.RecordCreditNote("CN/23", now), debitnote.ErrCreditNoteRecorded)
	require.Equal(t, "CN/22", d.SupplierCreditRef())
}

// A line's field refusal names its wire field (lines[i].<field>), so the port answers errors[that] = [code].
func TestNew_LineFieldRefusalsNameTheWireField(t *testing.T) {
	t.Parallel()
	second := goods()
	second.BatchID = "nope"
	_, err := debitnote.New(input(debitnote.ReasonExpired, goods(), second))
	fe, ok := fieldcheck.Of(err)
	require.True(t, ok, "%v", err)
	require.Equal(t, "lines[1].batch_id", fe.Field)
	require.Equal(t, "invalid_id", fe.Code)

	diff := debitnote.LineInput{Description: strings.Repeat("x", 201), Qty: 1, RatePaise: 50, GSTRateBps: 500}
	_, err = debitnote.New(input(debitnote.ReasonRateDifference, diff))
	fe, ok = fieldcheck.Of(err)
	require.True(t, ok, "%v", err)
	require.Equal(t, "lines[0].description", fe.Field)
	require.Equal(t, "too_long", fe.Code)
}
