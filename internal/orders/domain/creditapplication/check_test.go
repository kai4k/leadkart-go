package creditapplication_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/settlement"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receivable"
)

// checkFixture is a receipt of 10000 dated 2026-12-10 and two open invoices of one customer.
type checkFixture struct {
	src      creditapplication.Source
	balances map[creditapplication.DocRef]creditapplication.Balance
	lines    []creditapplication.Line
}

func newCheckFixture() checkFixture {
	party := newID()
	f := checkFixture{
		src: creditapplication.Source{Kind: creditapplication.SourceReceipt, ID: newID(), PartyID: party,
			DocumentDate: time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC), CreditPaise: 10000},
		balances: map[creditapplication.DocRef]creditapplication.Balance{},
	}
	for _, out := range []int64{6000, 5000} {
		ref := creditapplication.DocRef{Kind: creditapplication.TargetInvoice, ID: newID()}
		f.balances[ref] = creditapplication.Balance{Ref: ref, PartyID: party, DocumentDate: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), OutstandingPaise: out}
		f.lines = append(f.lines, creditapplication.Line{TargetKind: ref.Kind, TargetID: ref.ID, AmountPaise: out - 1000})
	}
	return f
}

func (f checkFixture) check() error {
	return creditapplication.CheckLines(f.src, f.src.PartyID, f.balances, f.lines, appliedOn)
}

func (f checkFixture) ref(i int) creditapplication.DocRef {
	return creditapplication.DocRef{Kind: f.lines[i].TargetKind, ID: f.lines[i].TargetID}
}

func TestCheckLines_Refusals(t *testing.T) {
	t.Parallel()
	require.NoError(t, newCheckFixture().check())

	lineErr := func(t *testing.T, err error, index int, field string, want error) {
		t.Helper()
		var le *settlement.LineError
		require.ErrorAs(t, err, &le, "a line error")
		require.Equal(t, index, le.Index)
		require.Equal(t, field, le.Field)
		require.ErrorIs(t, err, want)
	}

	t.Run("a source of another customer than the batch", func(t *testing.T) {
		t.Parallel()
		f := newCheckFixture()
		err := creditapplication.CheckLines(f.src, newID(), f.balances, f.lines, appliedOn)
		require.ErrorIs(t, err, creditapplication.ErrNotSameParty)
		requireNoLineError(t, err)
		require.ErrorIs(t, creditapplication.CheckLines(f.src, "", f.balances, f.lines, appliedOn), creditapplication.ErrNotSameParty, "a blank party matches nothing")
		f.src.PartyID = ""
		require.ErrorIs(t, f.check(), creditapplication.ErrNotSameParty)
	})
	t.Run("applied before the source", func(t *testing.T) {
		t.Parallel()
		f := newCheckFixture()
		f.src.DocumentDate = appliedOn.AddDate(0, 0, 1)
		require.ErrorIs(t, f.check(), creditapplication.ErrAppliedBeforeDocument)
	})
	t.Run("applied on the source's own day", func(t *testing.T) {
		t.Parallel()
		f := newCheckFixture()
		f.src.DocumentDate = appliedOn
		require.NoError(t, f.check())
	})
	t.Run("a target of another customer", func(t *testing.T) {
		t.Parallel()
		f := newCheckFixture()
		b := f.balances[f.ref(1)]
		b.PartyID = newID()
		f.balances[f.ref(1)] = b
		lineErr(t, f.check(), 1, "target_id", creditapplication.ErrNotSameParty)
	})
	t.Run("a target that owes nothing", func(t *testing.T) {
		t.Parallel()
		f := newCheckFixture()
		b := f.balances[f.ref(0)]
		b.OutstandingPaise = 0
		f.balances[f.ref(0)] = b
		lineErr(t, f.check(), 0, "target_id", creditapplication.ErrTargetNotOpen)
	})
	t.Run("a target dated after the application", func(t *testing.T) {
		t.Parallel()
		f := newCheckFixture()
		b := f.balances[f.ref(1)]
		b.DocumentDate = appliedOn.AddDate(0, 0, 1)
		f.balances[f.ref(1)] = b
		lineErr(t, f.check(), 1, "target_id", creditapplication.ErrAppliedBeforeDocument)
	})
	t.Run("more than the target owes", func(t *testing.T) {
		t.Parallel()
		f := newCheckFixture()
		f.lines[1].AmountPaise = 5001
		f.src.CreditPaise = 20000 // within the source's credit: the sum is checked before the lines
		lineErr(t, f.check(), 1, "amount_paise", creditapplication.ErrExceedsOutstanding)
	})
	t.Run("more than the source holds", func(t *testing.T) {
		t.Parallel()
		f := newCheckFixture()
		f.src.CreditPaise = 8999
		require.ErrorIs(t, f.check(), creditapplication.ErrExceedsCredit)
		f.src.CreditPaise = 9000
		require.NoError(t, f.check(), "exactly the lines' sum")
	})
	t.Run("an unknown target", func(t *testing.T) {
		t.Parallel()
		f := newCheckFixture()
		delete(f.balances, f.ref(0))
		lineErr(t, f.check(), 0, "target_id", creditapplication.ErrNotFound)
	})
	t.Run("the first line refusal wins", func(t *testing.T) {
		t.Parallel()
		f := newCheckFixture()
		b := f.balances[f.ref(0)]
		b.PartyID = newID()
		f.balances[f.ref(0)] = b
		f.lines[1].AmountPaise = 5001 // over its target too, but line 0 comes first
		f.src.CreditPaise = 20000     // the sum is within the source's credit
		lineErr(t, f.check(), 0, "target_id", creditapplication.ErrNotSameParty)
	})
}

func TestCheckLines_OnAccountOpeningIsNeverATarget(t *testing.T) {
	t.Parallel()
	f := newCheckFixture()
	ref := creditapplication.DocRef{Kind: creditapplication.TargetOpening, ID: newID()}
	// an on-account opening that nevertheless reads as owing is still no target
	f.balances[ref] = creditapplication.Balance{Ref: ref, PartyID: f.src.PartyID, DocumentDate: appliedOn, OutstandingPaise: 500, OnAccount: true}
	f.lines = []creditapplication.Line{{TargetKind: ref.Kind, TargetID: ref.ID, AmountPaise: 100}}
	err := f.check()
	var le *settlement.LineError
	require.ErrorAs(t, err, &le)
	require.ErrorIs(t, err, creditapplication.ErrTargetNotOpen)
	require.Equal(t, "target_id", le.Field)
}

func requireNoLineError(t *testing.T, err error) {
	t.Helper()
	var le *settlement.LineError
	require.NotErrorAs(t, err, &le, "a source-level refusal is no line error")
}

func TestCheckLines_BoundariesAndSourceLevelRefusals(t *testing.T) {
	t.Parallel()
	f := newCheckFixture()
	// a target owing exactly 1 paisa, applied for exactly 1 paisa
	ref := f.ref(0)
	b := f.balances[ref]
	b.OutstandingPaise = 1
	f.balances[ref] = b
	f.lines = f.lines[:1]
	f.lines[0].AmountPaise = 1
	require.NoError(t, f.check(), "outstanding == 1 and amount == outstanding")
	f.lines[0].AmountPaise = 2
	require.ErrorIs(t, f.check(), creditapplication.ErrExceedsOutstanding)

	// the source-level refusals are plain errors, never LineErrors
	g := newCheckFixture()
	g.src.DocumentDate = appliedOn.AddDate(0, 0, 1)
	err := g.check()
	require.ErrorIs(t, err, creditapplication.ErrAppliedBeforeDocument)
	requireNoLineError(t, err)
	g = newCheckFixture()
	g.src.CreditPaise = 1
	err = g.check()
	require.ErrorIs(t, err, creditapplication.ErrExceedsCredit)
	requireNoLineError(t, err)
	g = newCheckFixture()
	err = creditapplication.CheckLines(g.src, newID(), g.balances, g.lines, appliedOn)
	requireNoLineError(t, err)
}

// One refusal contract for the customer's and the supplier's credit (plan 1 purchase as merged): the source's refusals
// come first, in this order: the source's customer, its date, that it holds credit at all (Source.NoCredit), then the
// lines' sum against its credit (exceeds_credit); only then each line, in request order. A request that breaks a source
// rule and a line rule answers the source's.
func TestCheckLines_SourceRefusalsComeBeforeAnyLine(t *testing.T) {
	t.Parallel()
	noCredit := fmt.Errorf("%w: the receipt is cancelled", creditapplication.ErrSourceNotCredit)
	breakLine := func(f *checkFixture) { f.lines[0].AmountPaise, f.src.CreditPaise = 6001, 20000 } // more than invoice 0 owes, within the credit
	for name, tc := range map[string]struct {
		source func(f *checkFixture)
		want   error
	}{
		"applied before the source, which holds no credit": {
			func(f *checkFixture) { f.src.DocumentDate, f.src.NoCredit = appliedOn.AddDate(0, 0, 1), noCredit },
			creditapplication.ErrAppliedBeforeDocument,
		},
		"a source that holds no credit, and a line over its target": {
			func(f *checkFixture) { f.src.NoCredit = noCredit }, creditapplication.ErrSourceNotCredit,
		},
		"a source that holds no credit, and more than its credit": {
			func(f *checkFixture) { f.src.NoCredit, f.src.CreditPaise = noCredit, 1 }, creditapplication.ErrSourceNotCredit,
		},
		"more than the source holds, and a line over its target": {
			func(f *checkFixture) { f.src.CreditPaise = 1 }, creditapplication.ErrExceedsCredit,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newCheckFixture()
			breakLine(&f)
			lineOnly := f.check()
			require.ErrorIs(t, lineOnly, creditapplication.ErrExceedsOutstanding, "the line alone is refused")
			tc.source(&f)
			err := f.check()
			require.ErrorIs(t, err, tc.want)
			requireNoLineError(t, err)
		})
	}
}

// No refusal text names a customer: the batch's party may not be the caller's to see, nor the source's.
func TestCheckLines_RefusalsNameNoCustomer(t *testing.T) {
	t.Parallel()
	f := newCheckFixture()
	party := newID()
	err := creditapplication.CheckLines(f.src, party, f.balances, f.lines, appliedOn)
	require.ErrorIs(t, err, creditapplication.ErrNotSameParty)
	require.NotContains(t, err.Error(), f.src.PartyID)
	require.NotContains(t, err.Error(), party)
	require.NotContains(t, err.Error(), f.src.ID)
}

// An invoice issued whose receivable has not opened yet (its money step follows the issue by event) has no balance to
// settle: a line naming it is refused receivable_opening on target_id, after its customer and before anything its
// placeholder numbers would say.
func TestCheckLines_AnInvoiceStillOpeningIsNoTarget(t *testing.T) {
	t.Parallel()
	f := newCheckFixture()
	b := f.balances[f.ref(1)]
	b.ReceivableOpening, b.OutstandingPaise = true, 0
	f.balances[f.ref(1)] = b
	err := f.check()
	var le *settlement.LineError
	require.ErrorAs(t, err, &le)
	require.Equal(t, 1, le.Index)
	require.Equal(t, "target_id", le.Field)
	require.ErrorIs(t, err, receivable.ErrOpening)

	b.PartyID = newID()
	f.balances[f.ref(1)] = b
	require.ErrorIs(t, f.check(), creditapplication.ErrNotSameParty, "another customer's, first")
}

// Final money review I1, re-review N2: an invoice whose order is cancelled and not settled yet is frozen: no target (409
// order_settling on the line), though it still owes until the settlement issues the cancellation note: credit applied
// to it then would be refunded by a settlement nobody chose it for.
func TestCheckLines_AnInvoiceOfAnOrderBeingSettledIsNoTarget(t *testing.T) {
	t.Parallel()
	f := newCheckFixture()
	ref := creditapplication.DocRef{Kind: creditapplication.TargetInvoice, ID: newID()}
	f.balances[ref] = creditapplication.Balance{Ref: ref, PartyID: f.src.PartyID, DocumentDate: appliedOn, OutstandingPaise: 80_000,
		OrderSettling: true}
	f.lines = []creditapplication.Line{{TargetKind: ref.Kind, TargetID: ref.ID, AmountPaise: 100}}
	err := f.check()
	var le *settlement.LineError
	require.ErrorAs(t, err, &le)
	require.ErrorIs(t, err, creditapplication.ErrOrderSettling)
	require.Equal(t, "target_id", le.Field)
}

// Re-review N2: a reversal or a source that names an invoice of an order being settled is refused, whichever side the
// invoice is on; any other document passes.
func TestCheckNotSettling(t *testing.T) {
	t.Parallel()
	settling := creditapplication.DocRef{Kind: creditapplication.TargetInvoice, ID: newID()}
	open := creditapplication.DocRef{Kind: creditapplication.TargetInvoice, ID: newID()}
	balances := map[creditapplication.DocRef]creditapplication.Balance{
		settling: {Ref: settling, OrderSettling: true},
		open:     {Ref: open},
	}
	require.NoError(t, creditapplication.CheckNotSettling(balances, []creditapplication.DocRef{open}))
	require.NoError(t, creditapplication.CheckNotSettling(balances, nil))
	require.ErrorIs(t, creditapplication.CheckNotSettling(balances, []creditapplication.DocRef{open, settling}), creditapplication.ErrOrderSettling)
}
