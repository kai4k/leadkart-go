package query_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/settlement"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
)

// docParties is a balance reader over document -> customer; it counts its reads.
type docParties struct {
	party map[creditapplication.DocRef]string
	reads *int
}

func (d docParties) Balances(_ context.Context, _ tenant.ID, _ int, refs []creditapplication.DocRef) (map[creditapplication.DocRef]creditapplication.Balance, error) {
	*d.reads++
	out := map[creditapplication.DocRef]creditapplication.Balance{}
	for _, ref := range refs {
		if p, ok := d.party[ref]; ok {
			out[ref] = creditapplication.Balance{Ref: ref, PartyID: p}
		}
	}
	return out, nil
}

// Review M5 (ADR 0075 opacity): the documents of a credit write are probed for the caller's lead scope. A source or a
// target that is not there, or of a customer the caller does not see, is creditapplication.ErrNotFound (a target's on
// its line, the first in request order); a document of another customer the caller sees passes (the command answers
// not_same_party); a caller who sees the whole company reads nothing; a kind outside the catalogue is the command's.
func TestCreditDocumentsScope_HidesWhatTheCallerCannotSee(t *testing.T) {
	t.Parallel()
	b := newReceiptBooks()
	hidden, seen := uuid.NewString(), uuid.NewString() // a peer's customer, and another of the caller's
	b.leads.assignee[hidden], b.leads.assignee[seen] = scopePeer, scopeMe
	receiptOf := func(lead string) string {
		r, err := receipt.New(receipt.NewInput{ID: receipt.ID(uuid.NewString()), TenantID: b.tid, NumberSeq: 1, CustomerLeadID: lead, AmountPaise: 1_000,
			Method: payment.MethodUPI, ReceivedOn: receiptsClock.Truncate(24 * time.Hour), By: b.by, Now: receiptsClock})
		require.NoError(t, err)
		require.NoError(t, b.receipts.Add(t.Context(), r))
		return r.ID().String()
	}
	mine, theirs, another := receiptOf(b.lead), receiptOf(hidden), receiptOf(seen)
	bill := func() creditapplication.DocRef {
		return creditapplication.DocRef{Kind: creditapplication.TargetOpening, ID: uuid.NewString()}
	}
	myBill, theirBill, invoice := bill(), bill(), creditapplication.DocRef{Kind: creditapplication.TargetInvoice, ID: uuid.NewString()}
	reads := 0
	h := query.NewCreditDocumentsScopeHandler(b.receipts, docParties{reads: &reads, party: map[creditapplication.DocRef]string{
		myBill: b.lead, theirBill: hidden, invoice: hidden}}, b.leads)
	me := scopeOf(t, leadscope.Input{MembershipID: scopeMe})
	line := func(ref creditapplication.DocRef) creditapplication.Line {
		return creditapplication.Line{TargetKind: ref.Kind, TargetID: ref.ID, AmountPaise: 1}
	}
	ask := func(kind creditapplication.SourceKind, source string, scope leadscope.Scope, lines ...creditapplication.Line) error {
		return h.Handle(t.Context(), query.CreditDocumentsScopeQuery{TenantID: b.tid, SourceKind: kind, SourceID: source, Lines: lines, Scope: scope})
	}

	require.NoError(t, ask(creditapplication.SourceReceipt, mine, me, line(myBill)))
	require.NoError(t, ask(creditapplication.SourceReceipt, another, me, line(myBill)), "another customer the caller sees: the command's")
	require.ErrorIs(t, ask(creditapplication.SourceReceipt, theirs, me, line(myBill)), creditapplication.ErrNotFound, "a receipt the caller cannot see")
	require.ErrorIs(t, ask(creditapplication.SourceReceipt, uuid.NewString(), me, line(myBill)), creditapplication.ErrNotFound,
		"a receipt that is not there: the same answer")
	require.ErrorIs(t, ask(creditapplication.SourceInvoice, invoice.ID, me, line(myBill)), creditapplication.ErrNotFound, "an invoice the caller cannot see")
	require.ErrorIs(t, ask(creditapplication.SourceOpening, uuid.NewString(), me, line(myBill)), creditapplication.ErrNotFound)

	err := ask(creditapplication.SourceReceipt, mine, me, line(myBill), line(theirBill), line(bill()))
	var le *settlement.LineError
	require.ErrorAs(t, err, &le, "a target the caller cannot see")
	require.Equal(t, 1, le.Index)
	require.Equal(t, "target_id", le.Field)
	require.ErrorIs(t, err, creditapplication.ErrNotFound)
	require.ErrorAs(t, ask("", "", me, line(myBill), line(bill())), &le, "a receipt applied as it is entered: its bills only")
	require.Equal(t, 1, le.Index)
	require.NoError(t, ask("cheque", uuid.NewString(), me, creditapplication.Line{TargetKind: "cheque", TargetID: uuid.NewString()}),
		"a kind outside the catalogue is the command's 422")

	reads = 0
	require.NoError(t, ask(creditapplication.SourceReceipt, theirs, leadscope.All(), line(theirBill)), "the whole company sees it")
	require.Zero(t, reads, "and reads nothing")

	failing := query.NewCreditDocumentsScopeHandler(b.receipts, docParties{reads: &reads, party: map[creditapplication.DocRef]string{myBill: b.lead}},
		&leadsFake{assignee: b.leads.assignee, err: errors.New("the directory is down")})
	err = failing.Handle(t.Context(), query.CreditDocumentsScopeQuery{TenantID: b.tid, Lines: []creditapplication.Line{line(myBill)}, Scope: me})
	require.Error(t, err)
	require.NotErrorIs(t, err, creditapplication.ErrNotFound, "a lookup's fault is never a not-found")
}
