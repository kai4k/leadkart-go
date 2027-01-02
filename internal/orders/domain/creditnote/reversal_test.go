package creditnote_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber/invoicenumbertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

func reversal(seq int64) creditnote.ReversalInput {
	return creditnote.ReversalInput{
		ID: creditnote.ID(ids.NewV7().String()), Number: invoicenumbertest.Number(invoicenumber.KindDebitNote, "2026-27", seq),
		Reason: " entered on the wrong bill ", IssuedAt: fixedNow().Add(time.Hour), IssuedByMembership: memberid.ID(ids.NewV7().String()),
	}
}

func TestReverse_ADebitNoteTakesTheMoneyBack(t *testing.T) {
	t.Parallel()
	line := item("p1", "30049099", 3, 1000, 1800)
	line.Batches = []quotation.LineBatch{{BatchID: "a", BatchNumber: "A1", Quantity: 3}}
	inv := issue(t, quotation.TaxBasis{CompanyState: "29", PlaceOfSupply: "29"}, line)
	all := []creditnote.LineRequest{{Line: 0, Returns: []creditnote.Return{returned("a", 3, creditnote.ConditionSaleable)}}}
	credit, err := creditnote.Price(inv, nil, all, rule)
	require.NoError(t, err)
	original := note(t, inv, credit, 1)

	debit, err := creditnote.NewReversal(original, reversal(1))
	require.NoError(t, err)

	require.Equal(t, invoicenumber.KindDebitNote, debit.Kind())
	require.Equal(t, "DBN/26-27/00001", debit.Number().String())
	require.Equal(t, original.ID(), debit.ReversesID())
	require.Equal(t, original.InvoiceID(), debit.InvoiceID())
	require.Equal(t, "entered on the wrong bill", debit.Reason())
	require.Equal(t, -original.AmountPaise(), debit.AmountPaise())
	require.Equal(t, -original.TaxablePaise(), debit.TaxablePaise())
	require.Equal(t, -original.Tax().CGST, debit.Tax().CGST)
	require.Equal(t, -original.Lines()[0].Units, debit.Lines()[0].Units)
	require.Empty(t, debit.Lines()[0].Returns, "the units are named on the note reversed")
	require.Nil(t, debit.Restock())

	existing := []*creditnote.CreditNote{original, debit}
	require.Equal(t, inv.Totals().GrandTotalPaise, creditnote.RemainingPaise(inv.Totals().GrandTotalPaise, existing))
	again, err := creditnote.Price(inv, existing, all, rule)
	require.NoError(t, err, "the same units can be returned on a corrected note")
	require.Equal(t, credit.AmountPaise, again.AmountPaise)
}

func TestReverse_OnlyACreditNoteOnce(t *testing.T) {
	t.Parallel()
	inv := issue(t, quotation.TaxBasis{CompanyState: "29", PlaceOfSupply: "29"}, item("p1", "30049099", 1, 1000, 1800))
	credit, err := creditnote.Price(inv, nil, []creditnote.LineRequest{{Line: 0, TaxablePaise: 100}}, rule)
	require.NoError(t, err)
	original := note(t, inv, credit, 1)
	debit, err := creditnote.NewReversal(original, reversal(1))
	require.NoError(t, err)

	_, err = creditnote.NewReversal(debit, reversal(2))
	require.ErrorIs(t, err, creditnote.ErrNotReversible, "a debit note is not reversed")
	cancellation := sampleCDN(t, original.TenantID(), original.InvoiceID(), invoicenumber.KindCancellationNote, 1)
	_, err = creditnote.NewReversal(cancellation, reversal(2))
	require.ErrorIs(t, err, creditnote.ErrNotReversible, "the order stays cancelled")
	noReason := reversal(2)
	noReason.Reason = "  "
	_, err = creditnote.NewReversal(original, noReason)
	require.ErrorIs(t, err, creditnote.ErrInvalid)

	require.True(t, creditnote.IsReversed([]*creditnote.CreditNote{original, debit}, original.ID()))
	require.False(t, creditnote.IsReversed([]*creditnote.CreditNote{original}, original.ID()))
}

func TestCheckCreditNoteCount_ReversedNotesDoNotCount(t *testing.T) {
	t.Parallel()
	original := sampleCDN(t, "t", "i", invoicenumber.KindCreditNote, 1)
	debit, err := creditnote.NewReversal(original, reversal(1))
	require.NoError(t, err)
	existing := []*creditnote.CreditNote{}
	for range creditnote.MaxCreditNotesPerInvoice {
		existing = append(existing, original)
	}
	require.ErrorIs(t, creditnote.CheckCreditNoteCount(existing), creditnote.ErrTooManyCreditNotes)
	require.NoError(t, creditnote.CheckCreditNoteCount(append(existing, debit)))
}

// A note with goods is reversed once Inventory has taken them out again; a refusal leaves it standing.
func TestRestock_ReversalWaitsForTheGoodsBack(t *testing.T) {
	t.Parallel()
	by := memberid.ID("m")
	pending := creditnote.NewRestock(fixedNow())
	require.ErrorIs(t, pending.RequestReversal(ask("a1", by)), creditnote.ErrRestockPending)

	r := creditnote.RestockFromDB(fixedNow(), fixedNow(), creditnote.Reversal{})
	require.NoError(t, r.RequestReversal(ask("a1", by)))
	require.ErrorIs(t, r.RequestReversal(ask("a1", by)), creditnote.ErrReversalPending)
	require.Equal(t, creditnote.Reversal{RequestID: "a1", RequestedBy: by, Reason: "wrong", RequestedAt: fixedNow()}, r.Reversal())

	require.False(t, r.RefuseReversal("a0", "stock_moved"), "an answer to an earlier attempt")
	require.True(t, r.RefuseReversal("a1", "stock_moved"))
	require.False(t, r.RefuseReversal("a1", "stock_moved"), "a redelivered answer changes nothing")
	require.Equal(t, "stock_moved", r.Reversal().Refusal)

	require.NoError(t, r.RequestReversal(ask("a2", by)), "asked again after the stock is found")
	require.Empty(t, r.Reversal().Refusal)
	require.False(t, r.RefuseReversal("a1", "stock_moved"), "the old refusal does not refuse the new attempt")
}

func TestRestock_FinishReversalOnceForTheWaitingAttempt(t *testing.T) {
	t.Parallel()
	r := creditnote.RestockFromDB(fixedNow(), fixedNow(), creditnote.Reversal{})
	require.NoError(t, r.RequestReversal(ask("a1", memberid.ID("m"))))

	require.False(t, r.FinishReversal("a0"), "an answer to an earlier attempt")
	require.True(t, r.FinishReversal("a1"))
	require.Equal(t, creditnote.Reversal{}, r.Reversal(), "the debit note is the record from here")
	require.False(t, r.FinishReversal("a1"), "a redelivered answer mints no second debit note")
}

func ask(requestID string, by memberid.ID) creditnote.Reversal {
	return creditnote.Reversal{RequestID: requestID, RequestedBy: by, Reason: "wrong", RequestedAt: fixedNow()}
}
