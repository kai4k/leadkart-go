package debitnote_test

import (
	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/stretchr/testify/require"
	"strings"
	"testing"
	"time"
)

var now = time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)

func input(reason debitnote.Reason, lines ...debitnote.LineInput) debitnote.NewInput {
	return debitnote.NewInput{ID: debitnote.ID(ids.NewV7().String()), TenantID: tenancy.ID(ids.NewV7().String()), NumberSeq: 1,
		Actor: memberid.ID(ids.NewV7().String()), SupplierID: ids.NewV7().String(), Reason: reason, Lines: lines, Now: now}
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

// A supplier's credit note is recorded with its own number, date and amount, which may differ from the note's,
// and can be corrected: the row history keeps what was there before.
func TestRecordCreditNote(t *testing.T) {
	t.Parallel()
	d, err := debitnote.New(input(debitnote.ReasonExpired, goods()))
	require.NoError(t, err)
	d.PullEvents()
	cn := creditNote("CN/22")
	require.ErrorIs(t, d.RecordCreditNote(creditNote(" "), now), debitnote.ErrInvalid)
	require.ErrorIs(t, d.RecordCreditNote(debitnote.CreditNote{Ref: "CN/22", AmountPaise: 1}, now), debitnote.ErrInvalid, "no date")
	require.ErrorIs(t, d.RecordCreditNote(debitnote.CreditNote{Ref: "CN/22", Date: cn.Date}, now), debitnote.ErrInvalid, "no amount")
	require.ErrorIs(t, d.RecordCreditNote(debitnote.CreditNote{Ref: "CN/22", Date: now.AddDate(0, 0, 2), AmountPaise: 1}, now),
		debitnote.ErrInvalid, "a future date")
	require.NoError(t, d.RecordCreditNote(cn, now))
	require.Equal(t, "CN/22", d.SupplierCreditRef())
	require.Equal(t, cn.Date, d.SupplierCreditDate())
	require.Equal(t, cn.AmountPaise, d.SupplierCreditPaise())
	require.Len(t, d.PullEvents(), 1)
	require.EqualValues(t, 1, d.Version())
	require.NoError(t, d.RecordCreditNote(cn, now))
	require.Empty(t, d.PullEvents())
	cn.Ref, cn.AmountPaise = "CN/23", cn.AmountPaise-50
	require.NoError(t, d.RecordCreditNote(cn, now))
	require.Equal(t, "CN/23", d.SupplierCreditRef())
	require.Equal(t, cn.AmountPaise, d.SupplierCreditPaise())
	require.Len(t, d.PullEvents(), 1)
}

// The supplier's credit note keeps its tax by rate, which the register and the ITC reversal read. The rows add up
// to its total within a rupee and take only the note's own rates, so goods keep the rate they were billed at.
func TestRecordCreditNote_KeepsItsTaxByRate(t *testing.T) {
	t.Parallel()
	d, err := debitnote.New(input(debitnote.ReasonExpired, goods()))
	require.NoError(t, err)
	row := debitnote.CreditNoteTax{GSTRateBps: 500, TaxablePaise: 80000, CGSTPaise: 2000, SGSTPaise: 2000}
	with := func(rows ...debitnote.CreditNoteTax) debitnote.CreditNote {
		cn := creditNote("CN/1")
		cn.Tax = rows
		return cn
	}
	other, mixed, high, negative, short := row, row, row, row, row
	other.GSTRateBps = 1800
	mixed.IGSTPaise, mixed.TaxablePaise = 100, 79900
	high.CGSTPaise, high.TaxablePaise = 2200, 79800
	negative.SGSTPaise, negative.TaxablePaise = -2000, 84000
	short.TaxablePaise = 70000
	half := debitnote.CreditNoteTax{GSTRateBps: 500, TaxablePaise: 40000, CGSTPaise: 1000, SGSTPaise: 1000}
	for name, cn := range map[string]debitnote.CreditNote{"no rows": with(), "a rate not on the note": with(other),
		"IGST with CGST": with(mixed), "tax above the rate": with(high), "a negative head": with(negative),
		"rows short of the total": with(short), "a rate twice": with(half, half)} {
		require.ErrorIs(t, d.RecordCreditNote(cn, now), debitnote.ErrInvalid, name)
	}
	require.NoError(t, d.RecordCreditNote(with(row), now))
	require.Equal(t, []debitnote.CreditNoteTax{row}, d.SupplierCreditTax())
}

// Where the note's lines at a rate are partly ineligible, the supplier's tax at that rate splits by taxable value.
func TestRecordCreditNote_SplitsTheIneligibleShare(t *testing.T) {
	t.Parallel()
	eligible, blocked := goods(), goods()
	blocked.Qty, blocked.CGSTPaise, blocked.SGSTPaise, blocked.ITCIneligible = 10, 1000, 1000, true
	d, err := debitnote.New(input(debitnote.ReasonExpired, eligible, blocked))
	require.NoError(t, err)
	cn := creditNote("CN/1")
	cn.AmountPaise = 126000
	cn.Tax = []debitnote.CreditNoteTax{{GSTRateBps: 500, TaxablePaise: 120000, CGSTPaise: 3000, SGSTPaise: 3000}}
	require.NoError(t, d.RecordCreditNote(cn, now))
	require.Equal(t, []debitnote.CreditNoteTax{
		{GSTRateBps: 500, TaxablePaise: 80000, CGSTPaise: 2000, SGSTPaise: 2000},
		{GSTRateBps: 500, TaxablePaise: 40000, CGSTPaise: 1000, SGSTPaise: 1000, ITCIneligible: true},
	}, d.SupplierCreditTax())
}

// A note is dated today unless a day is given, which is never ahead of today nor before its bill.
func TestNew_NoteDate(t *testing.T) {
	t.Parallel()
	today := company.BusinessDay(now)
	d, err := debitnote.New(input(debitnote.ReasonExpired, goods()))
	require.NoError(t, err)
	require.Equal(t, today, d.NoteDate())

	in := input(debitnote.ReasonExpired, goods())
	in.NoteDate, in.ReasonText = today.AddDate(0, 0, -3), "  broken seals  "
	d, err = debitnote.New(in)
	require.NoError(t, err)
	require.Equal(t, today.AddDate(0, 0, -3), d.NoteDate())
	require.Equal(t, "broken seals", d.ReasonText())

	in.NoteDate = today.AddDate(0, 0, 1)
	_, err = debitnote.New(in)
	require.ErrorIs(t, err, debitnote.ErrInvalid, "a future date")
	in.NoteDate, in.BillDate = today.AddDate(0, 0, -3), today.AddDate(0, 0, -2)
	_, err = debitnote.New(in)
	require.ErrorIs(t, err, debitnote.ErrInvalid, "before the bill")
}

func creditNote(ref string) debitnote.CreditNote {
	return debitnote.CreditNote{Ref: ref, Date: company.BusinessDay(now), AmountPaise: 84000,
		Tax: []debitnote.CreditNoteTax{{GSTRateBps: 500, TaxablePaise: 80000, CGSTPaise: 2000, SGSTPaise: 2000}}}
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
		require.ErrorIs(t, d.RecordCreditNote(creditNote("CN/1"), now), debitnote.ErrFailed, "a failed note takes no supplier credit note")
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
		require.NoError(t, d.Resend(later))
		require.Equal(t, later, d.RequestedAt())
		_, ok := d.PullEvents()[0].(debitnote.Recorded)
		require.True(t, ok)
	})
}

// Review focus 4: a bill-less note holds credit to apply only once it is issued; a pending, a failed note
// and one that names a bill (its amount already lowered that bill) are no source.
func TestDebitNote_UnappliedOnlyWhenIssuedWithoutBill(t *testing.T) {
	t.Parallel()
	t.Run("pending, then issued", func(t *testing.T) {
		t.Parallel()
		d := pendingNote(t)
		require.Zero(t, d.UnappliedPaise())
		require.ErrorIs(t, d.UseCredit(1, now), creditapplication.ErrSourceNotCredit)
		require.NoError(t, d.Issue(now))
		require.Equal(t, d.Amount(), d.UnappliedPaise())
		d.PullEvents()

		require.ErrorIs(t, d.UseCredit(d.Amount()+1, now), creditapplication.ErrExceedsCredit)
		require.ErrorIs(t, d.UseCredit(0, now), debitnote.ErrInvalid)
		v := d.Version()
		require.NoError(t, d.UseCredit(4000, now))
		require.Equal(t, d.Amount()-4000, d.UnappliedPaise())
		require.Equal(t, v+1, d.Version())
		require.ErrorIs(t, d.RestoreCredit(4001, now), debitnote.ErrInvalid, "more than was applied")
		require.ErrorIs(t, d.RestoreCredit(0, now), debitnote.ErrInvalid)
		require.NoError(t, d.RestoreCredit(4000, now))
		require.Equal(t, d.Amount(), d.UnappliedPaise())
		require.Empty(t, d.PullEvents(), "the application records the fact")
	})
	t.Run("with a bill", func(t *testing.T) {
		t.Parallel()
		in := input(debitnote.ReasonExpired, goods())
		in.BillID = ids.NewV7().String()
		d, err := debitnote.New(in)
		require.NoError(t, err)
		require.NoError(t, d.Issue(now))
		require.Zero(t, d.UnappliedPaise())
		require.ErrorIs(t, d.UseCredit(1, now), creditapplication.ErrSourceNotCredit)
		require.ErrorIs(t, d.RestoreCredit(1, now), debitnote.ErrInvalid)
	})
	t.Run("failed", func(t *testing.T) {
		t.Parallel()
		d := pendingNote(t)
		require.NoError(t, d.Fail(debitnote.Failure{Code: debitnote.FailureBatchNotFound, BatchID: d.Lines()[0].BatchID}, now))
		require.Zero(t, d.UnappliedPaise())
		require.ErrorIs(t, d.UseCredit(1, now), creditapplication.ErrSourceNotCredit)
	})
	t.Run("issued at once, without a bill", func(t *testing.T) {
		t.Parallel()
		short := debitnote.LineInput{Description: "short supply", Qty: 10, RatePaise: 4000, GSTRateBps: 500, CGSTPaise: 1000, SGSTPaise: 1000}
		d, err := debitnote.New(input(debitnote.ReasonShort, short))
		require.NoError(t, err)
		require.Equal(t, debitnote.StatusIssued, d.Status())
		require.Equal(t, d.Amount(), d.UnappliedPaise())
	})
	t.Run("rehydrated", func(t *testing.T) {
		t.Parallel()
		d := debitnote.UnmarshalFromDB(debitnote.Snapshot{ID: debitnote.ID(ids.NewV7().String()), Status: debitnote.StatusIssued, UnappliedPaise: 700})
		require.EqualValues(t, 700, d.UnappliedPaise())
	})
}

func TestAbandon_APendingNoteAsksInventoryToRefuseItsRequest(t *testing.T) {
	t.Parallel()
	d := pendingNote(t)
	d.PullEvents()
	by := memberid.ID(ids.NewV7().String())

	require.NoError(t, d.Abandon(by, now))
	got := d.PullEvents()
	require.Len(t, got, 1)
	require.Equal(t, by, got[0].(debitnote.Abandoned).RequestedBy)
	require.Equal(t, debitnote.StatusPending, d.Status())

	require.NoError(t, d.Fail(debitnote.Failure{Code: debitnote.FailureAbandoned}, now))
	require.ErrorIs(t, d.Abandon(by, now), debitnote.ErrNotPending)
}
