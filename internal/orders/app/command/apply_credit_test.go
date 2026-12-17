package command_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/settlement"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receivable"
)

func (b *creditBooks) applyCmd(kind creditapplication.SourceKind, source string, lines ...creditapplication.Line) command.ApplyCreditCommand {
	return command.ApplyCreditCommand{TenantID: b.tid, Author: b.author, PartyID: b.lead, SourceKind: kind, SourceID: source,
		AppliedOn: day("2026-05-31"), Lines: lines}
}

// Each kind of credit applies to the customer's open bills under the customer's money lock: a receipt's money on
// account (the receipt gives up the lines' sum), an on-account opening and an overpaid invoice (their receivables move
// with the applications). One batch from the source, by the command's author, on the day asked; the answer names the
// source.
func TestApplyCredit_FromReceiptOpeningAndInvoice(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		source func(t *testing.T, b *creditBooks) (creditapplication.SourceKind, string)
		amount int64
		// onAccount is the receipt's money on account after the write (a receipt source only)
		onAccount int64
	}{
		"a receipt's money on account": {
			source: func(t *testing.T, b *creditBooks) (creditapplication.SourceKind, string) {
				return creditapplication.SourceReceipt, b.storedReceipt(t, b.lead, nil).ID().String()
			},
			amount: 6_000, onAccount: 4_000,
		},
		"an on-account opening": {
			source: func(_ *testing.T, b *creditBooks) (creditapplication.SourceKind, string) {
				return creditapplication.SourceOpening, b.onAccountOpening(5_000)
			},
			amount: 5_000,
		},
		"an overpaid invoice": {
			source: func(_ *testing.T, b *creditBooks) (creditapplication.SourceKind, string) {
				return creditapplication.SourceInvoice, b.doc(creditapplication.TargetInvoice, b.lead, -2_000)
			},
			amount: 2_000,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newCreditBooks()
			kind, source := tc.source(t, b)
			target := b.doc(creditapplication.TargetOpening, b.lead, 50_000)

			got, err := b.applyCredit().Handle(t.Context(), b.applyCmd(kind, source, openingLine(target, tc.amount)))
			require.NoError(t, err)
			require.Equal(t, command.SourceRef{Kind: kind, ID: source}, got)
			require.Equal(t, []string{b.lead}, b.money.locked)
			require.Equal(t, 1, b.apps.Batches)
			require.Len(t, b.apps.Rows, 1)
			for _, a := range b.apps.Rows {
				require.Equal(t, kind, a.SourceKind())
				require.Equal(t, source, a.SourceID())
				require.Equal(t, target, a.TargetID())
				require.Equal(t, tc.amount, a.AmountPaise())
				require.Equal(t, b.author, a.Author())
				require.Equal(t, day("2026-05-31"), a.AppliedOn())
			}
			if kind == creditapplication.SourceReceipt {
				require.Equal(t, tc.onAccount, b.receipts.Receipts[receipt.ID(source)].OnAccountPaise())
			}
		})
	}
}

// An apply with no date is applied on the business day.
func TestApplyCredit_NoDateIsTheBusinessDay(t *testing.T) {
	t.Parallel()
	b := newCreditBooks()
	source := b.onAccountOpening(5_000)
	cmd := b.applyCmd(creditapplication.SourceOpening, source, invoiceLine(b.doc(creditapplication.TargetInvoice, b.lead, 9_000), 1_000))
	cmd.AppliedOn = time.Time{}
	_, err := b.applyCredit().Handle(t.Context(), cmd)
	require.NoError(t, err)
	for _, a := range b.apps.Rows {
		require.Equal(t, businessDay, a.AppliedOn())
	}
}

// Every refusal of the apply-credit vocabulary writes nothing: no batch, the receipt's money on account as it was. What
// an unlocked read of an immutable fact decides (the source's or a target's customer, a document that is not there) and
// what the command alone decides (its shape, its date) are refused before the money lock.
func TestApplyCredit_Refusals(t *testing.T) {
	t.Parallel()
	type setup struct {
		b      *creditBooks
		rc     *receipt.Receipt // the customer's receipt of 10,000 received on 2026-05-20, on account 10,000
		inv    string           // the customer's invoice owing 9,000, dated 2026-05-01
		inv2   string           // another such invoice
		credit string           // the customer's on-account opening holding 5,000
	}
	for name, tc := range map[string]struct {
		cmd    func(t *testing.T, s setup) command.ApplyCreditCommand
		want   error
		field  string // the LineError's field, when the refusal is a line's
		locked bool
	}{
		"date_in_future": {
			cmd: func(_ *testing.T, s setup) command.ApplyCreditCommand {
				c := s.b.applyCmd(creditapplication.SourceOpening, s.credit, invoiceLine(s.inv, 1_000))
				c.AppliedOn = day("2026-06-02")
				return c
			},
			want: command.ErrFutureDate,
		},
		"invalid: no lines": {
			cmd: func(_ *testing.T, s setup) command.ApplyCreditCommand {
				return s.b.applyCmd(creditapplication.SourceOpening, s.credit)
			},
			want: creditapplication.ErrInvalid,
		},
		"invalid: no author": {
			cmd: func(_ *testing.T, s setup) command.ApplyCreditCommand {
				c := s.b.applyCmd(creditapplication.SourceOpening, s.credit, invoiceLine(s.inv, 1_000))
				c.Author = creditapplication.Author{}
				return c
			},
			want: creditapplication.ErrInvalid,
		},
		"a receipt that is not there": {
			cmd: func(_ *testing.T, s setup) command.ApplyCreditCommand {
				return s.b.applyCmd(creditapplication.SourceReceipt, uuid.NewString(), invoiceLine(s.inv, 1_000))
			},
			want: creditapplication.ErrNotFound, // the source's not-found, as an opening's (credit_source_not_found)
		},
		"an opening that is not there": {
			cmd: func(_ *testing.T, s setup) command.ApplyCreditCommand {
				return s.b.applyCmd(creditapplication.SourceOpening, uuid.NewString(), invoiceLine(s.inv, 1_000))
			},
			want: creditapplication.ErrNotFound,
		},
		"not_same_party: another customer's receipt": {
			cmd: func(t *testing.T, s setup) command.ApplyCreditCommand {
				other := s.b.storedReceipt(t, uuid.NewString(), nil)
				return s.b.applyCmd(creditapplication.SourceReceipt, other.ID().String(), invoiceLine(s.inv, 1_000))
			},
			want: creditapplication.ErrNotSameParty,
		},
		"not_same_party: another customer's invoice": {
			cmd: func(_ *testing.T, s setup) command.ApplyCreditCommand {
				other := s.b.doc(creditapplication.TargetInvoice, uuid.NewString(), -2_000)
				return s.b.applyCmd(creditapplication.SourceInvoice, other, invoiceLine(s.inv, 1_000))
			},
			want: creditapplication.ErrNotSameParty,
		},
		"not_same_party: another customer's bill": {
			cmd: func(_ *testing.T, s setup) command.ApplyCreditCommand {
				other := s.b.doc(creditapplication.TargetInvoice, uuid.NewString(), 9_000)
				return s.b.applyCmd(creditapplication.SourceReceipt, s.rc.ID().String(), invoiceLine(s.inv, 1_000), invoiceLine(other, 1_000))
			},
			want: creditapplication.ErrNotSameParty, field: "target_id",
		},
		"a bill that is not there": {
			cmd: func(_ *testing.T, s setup) command.ApplyCreditCommand {
				return s.b.applyCmd(creditapplication.SourceReceipt, s.rc.ID().String(), invoiceLine(s.inv, 1_000), invoiceLine(uuid.NewString(), 1_000))
			},
			want: creditapplication.ErrNotFound, field: "target_id",
		},
		"exceeds_credit": {
			cmd: func(_ *testing.T, s setup) command.ApplyCreditCommand {
				return s.b.applyCmd(creditapplication.SourceReceipt, s.rc.ID().String(), invoiceLine(s.inv, 6_000), invoiceLine(s.inv2, 5_000))
			},
			want: creditapplication.ErrExceedsCredit, locked: true,
		},
		"exceeds_credit: an opening": {
			cmd: func(_ *testing.T, s setup) command.ApplyCreditCommand {
				return s.b.applyCmd(creditapplication.SourceOpening, s.credit, invoiceLine(s.inv, 5_001))
			},
			want: creditapplication.ErrExceedsCredit, locked: true,
		},
		"exceeds_outstanding": {
			cmd: func(_ *testing.T, s setup) command.ApplyCreditCommand {
				return s.b.applyCmd(creditapplication.SourceReceipt, s.rc.ID().String(), invoiceLine(s.inv, 9_001))
			},
			want: creditapplication.ErrExceedsOutstanding, field: "amount_paise", locked: true,
		},
		"target_not_open: a paid bill": {
			cmd: func(_ *testing.T, s setup) command.ApplyCreditCommand {
				paid := s.b.doc(creditapplication.TargetInvoice, s.b.lead, 0)
				return s.b.applyCmd(creditapplication.SourceReceipt, s.rc.ID().String(), invoiceLine(paid, 1_000))
			},
			want: creditapplication.ErrTargetNotOpen, field: "target_id", locked: true,
		},
		"target_not_open: an on-account opening": {
			cmd: func(_ *testing.T, s setup) command.ApplyCreditCommand {
				return s.b.applyCmd(creditapplication.SourceReceipt, s.rc.ID().String(), openingLine(s.credit, 1_000))
			},
			want: creditapplication.ErrTargetNotOpen, field: "target_id", locked: true,
		},
		"source_not_credit: an invoice that owes": {
			cmd: func(_ *testing.T, s setup) command.ApplyCreditCommand {
				return s.b.applyCmd(creditapplication.SourceInvoice, s.inv2, invoiceLine(s.inv, 1_000))
			},
			want: creditapplication.ErrSourceNotCredit, locked: true,
		},
		"source_not_credit: a cancelled receipt": {
			cmd: func(t *testing.T, s setup) command.ApplyCreditCommand {
				rc := s.b.storedReceipt(t, s.b.lead, nil)
				require.NoError(t, rc.Cancel("entered twice", s.b.author, s.b.by, receipt.ForOrder{}, now()))
				return s.b.applyCmd(creditapplication.SourceReceipt, rc.ID().String(), invoiceLine(s.inv, 1_000))
			},
			want: creditapplication.ErrSourceNotCredit, locked: true,
		},
		"source_not_credit: a receipt pending for an order": {
			cmd: func(t *testing.T, s setup) command.ApplyCreditCommand {
				rc := s.b.storedReceipt(t, s.b.lead, func(in *receipt.NewInput) { in.OrderID = uuid.NewString() })
				return s.b.applyCmd(creditapplication.SourceReceipt, rc.ID().String(), invoiceLine(s.inv, 1_000))
			},
			want: creditapplication.ErrSourceNotCredit, locked: true,
		},
		"applied_before_document: the source's date": {
			cmd: func(_ *testing.T, s setup) command.ApplyCreditCommand {
				c := s.b.applyCmd(creditapplication.SourceReceipt, s.rc.ID().String(), invoiceLine(s.inv, 1_000))
				c.AppliedOn = day("2026-05-19")
				return c
			},
			want: creditapplication.ErrAppliedBeforeDocument, locked: true,
		},
		"applied_before_document: a bill's date": {
			cmd: func(_ *testing.T, s setup) command.ApplyCreditCommand {
				c := s.b.applyCmd(creditapplication.SourceOpening, s.credit, invoiceLine(s.inv, 1_000))
				c.AppliedOn = day("2026-04-30")
				return c
			},
			want: creditapplication.ErrAppliedBeforeDocument, field: "target_id", locked: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newCreditBooks()
			s := setup{b: b, rc: b.storedReceipt(t, b.lead, nil), inv: b.doc(creditapplication.TargetInvoice, b.lead, 9_000),
				inv2: b.doc(creditapplication.TargetInvoice, b.lead, 9_000), credit: b.onAccountOpening(5_000)}
			cmd := tc.cmd(t, s)

			_, err := b.applyCredit().Handle(t.Context(), cmd)
			require.ErrorIs(t, err, tc.want)
			var le *settlement.LineError
			if tc.field != "" {
				require.ErrorAs(t, err, &le)
				require.Equal(t, tc.field, le.Field)
			} else {
				require.NotErrorAs(t, err, &le, "a source-level refusal is no line's")
			}
			require.Zero(t, b.apps.Batches, "nothing written")
			require.EqualValues(t, 10_000, s.rc.OnAccountPaise(), "the receipt's money on account as it was")
			if tc.locked {
				require.Equal(t, []string{b.lead}, b.money.locked)
			} else {
				require.Empty(t, b.money.locked, "refused before the money lock")
			}
		})
	}
}

// One refusal contract with purchase: once the documents' customers are known (refused before the money lock), the
// source's refusals answer before any line's, for every kind of source: source_not_credit, then exceeds_credit on the
// lines' sum; only then the lines, in request order. Each request here breaks a source rule and a line rule.
func TestApplyCredit_SourceRefusalsComeBeforeAnyLine(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		cmd  func(t *testing.T, b *creditBooks, inv string) command.ApplyCreditCommand
		want error
	}{
		"a cancelled receipt, a line over its bill": {
			cmd: func(t *testing.T, b *creditBooks, inv string) command.ApplyCreditCommand {
				rc := b.storedReceipt(t, b.lead, nil)
				require.NoError(t, rc.Cancel("entered twice", b.author, b.by, receipt.ForOrder{}, now()))
				return b.applyCmd(creditapplication.SourceReceipt, rc.ID().String(), invoiceLine(inv, 9_001))
			},
			want: creditapplication.ErrSourceNotCredit,
		},
		"a receipt pending for an order, a paid bill": {
			cmd: func(t *testing.T, b *creditBooks, _ string) command.ApplyCreditCommand {
				rc := b.storedReceipt(t, b.lead, func(in *receipt.NewInput) { in.OrderID = uuid.NewString() })
				return b.applyCmd(creditapplication.SourceReceipt, rc.ID().String(), invoiceLine(b.doc(creditapplication.TargetInvoice, b.lead, 0), 1_000))
			},
			want: creditapplication.ErrSourceNotCredit,
		},
		"an opening that holds nothing, a line over its bill": {
			cmd: func(_ *testing.T, b *creditBooks, inv string) command.ApplyCreditCommand {
				return b.applyCmd(creditapplication.SourceOpening, b.doc(creditapplication.TargetOpening, b.lead, 0), invoiceLine(inv, 9_001))
			},
			want: creditapplication.ErrSourceNotCredit,
		},
		"an invoice that owes, a line over its bill": {
			cmd: func(_ *testing.T, b *creditBooks, inv string) command.ApplyCreditCommand {
				return b.applyCmd(creditapplication.SourceInvoice, b.doc(creditapplication.TargetInvoice, b.lead, 500), invoiceLine(inv, 9_001))
			},
			want: creditapplication.ErrSourceNotCredit,
		},
		"a receipt's 10,000, lines of 11,000 with one over its bill": {
			cmd: func(t *testing.T, b *creditBooks, inv string) command.ApplyCreditCommand {
				rc := b.storedReceipt(t, b.lead, nil)
				return b.applyCmd(creditapplication.SourceReceipt, rc.ID().String(), invoiceLine(inv, 9_001),
					invoiceLine(b.doc(creditapplication.TargetInvoice, b.lead, 9_000), 1_999))
			},
			want: creditapplication.ErrExceedsCredit,
		},
		"an opening's 5,000, a line of 6,000 over its bill": {
			cmd: func(_ *testing.T, b *creditBooks, _ string) command.ApplyCreditCommand {
				return b.applyCmd(creditapplication.SourceOpening, b.onAccountOpening(5_000),
					invoiceLine(b.doc(creditapplication.TargetInvoice, b.lead, 1_000), 6_000))
			},
			want: creditapplication.ErrExceedsCredit,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newCreditBooks()
			inv := b.doc(creditapplication.TargetInvoice, b.lead, 9_000)
			_, err := b.applyCredit().Handle(t.Context(), tc.cmd(t, b, inv))
			require.ErrorIs(t, err, tc.want)
			var le *settlement.LineError
			require.NotErrorAs(t, err, &le, "the source's refusal, not a line's")
			require.Zero(t, b.apps.Batches)
		})
	}
}

// A refusal says what is wrong, never whose: the caller may not be allowed to see another customer (lead scope, ADR
// 0075), so no refusal text carries that customer's id or the id of that customer's document.
func TestApplyCredit_RefusalsNameNoOtherParty(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]func(t *testing.T, b *creditBooks, other string) command.ApplyCreditCommand{
		"another customer's receipt": func(t *testing.T, b *creditBooks, other string) command.ApplyCreditCommand {
			rc := b.storedReceipt(t, other, nil)
			return b.applyCmd(creditapplication.SourceReceipt, rc.ID().String(), invoiceLine(b.doc(creditapplication.TargetInvoice, b.lead, 9_000), 1_000))
		},
		"another customer's invoice": func(_ *testing.T, b *creditBooks, other string) command.ApplyCreditCommand {
			return b.applyCmd(creditapplication.SourceInvoice, b.doc(creditapplication.TargetInvoice, other, -2_000),
				invoiceLine(b.doc(creditapplication.TargetInvoice, b.lead, 9_000), 1_000))
		},
		"another customer's bill": func(_ *testing.T, b *creditBooks, other string) command.ApplyCreditCommand {
			bill := b.doc(creditapplication.TargetInvoice, other, 9_000)
			return b.applyCmd(creditapplication.SourceOpening, b.onAccountOpening(5_000), invoiceLine(bill, 1_000))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newCreditBooks()
			other := uuid.NewString()
			cmd := tc(t, b, other)
			_, err := b.applyCredit().Handle(t.Context(), cmd)
			require.ErrorIs(t, err, creditapplication.ErrNotSameParty)
			require.NotContains(t, err.Error(), other, "no other customer's id")
		})
	}
}

// An invoice issued whose receivable has not opened yet is no "not found": it answers receivable_opening (409, as the
// write-off does), as a source and, on its line, as a target. Nothing is written; its customer is still checked first.
func TestApplyCredit_AnInvoiceStillOpening(t *testing.T) {
	t.Parallel()
	opening := func(b *creditBooks, lead string) string {
		id := uuid.NewString()
		b.balances.Put(creditapplication.Balance{Ref: creditapplication.DocRef{Kind: creditapplication.TargetInvoice, ID: id}, PartyID: lead,
			DocumentDate: day("2026-05-01"), ReceivableOpening: true})
		return id
	}
	t.Run("as the source", func(t *testing.T) {
		t.Parallel()
		b := newCreditBooks()
		_, err := b.applyCredit().Handle(t.Context(), b.applyCmd(creditapplication.SourceInvoice, opening(b, b.lead),
			invoiceLine(b.doc(creditapplication.TargetInvoice, b.lead, 9_000), 1_000)))
		require.ErrorIs(t, err, receivable.ErrOpening)
		var le *settlement.LineError
		require.NotErrorAs(t, err, &le)
		require.Zero(t, b.apps.Batches)
	})
	t.Run("as a target", func(t *testing.T) {
		t.Parallel()
		b := newCreditBooks()
		_, err := b.applyCredit().Handle(t.Context(), b.applyCmd(creditapplication.SourceOpening, b.onAccountOpening(5_000),
			invoiceLine(b.doc(creditapplication.TargetInvoice, b.lead, 9_000), 1_000), invoiceLine(opening(b, b.lead), 1_000)))
		require.ErrorIs(t, err, receivable.ErrOpening)
		var le *settlement.LineError
		require.ErrorAs(t, err, &le)
		require.Equal(t, 1, le.Index)
		require.Equal(t, "target_id", le.Field)
		require.Zero(t, b.apps.Batches)
	})
	t.Run("another customer's, as a target", func(t *testing.T) {
		t.Parallel()
		b := newCreditBooks()
		_, err := b.applyCredit().Handle(t.Context(), b.applyCmd(creditapplication.SourceOpening, b.onAccountOpening(5_000),
			invoiceLine(opening(b, uuid.NewString()), 1_000)))
		require.ErrorIs(t, err, creditapplication.ErrNotSameParty)
		require.Empty(t, b.money.locked, "refused before the money lock")
	})
}

// A receipt set against an invoice whose receivable has not opened yet is refused receivable_opening on the line, and
// takes no number.
func TestRecordReceipt_AnInvoiceStillOpening(t *testing.T) {
	t.Parallel()
	b := newCreditBooks()
	id := uuid.NewString()
	b.balances.Put(creditapplication.Balance{Ref: creditapplication.DocRef{Kind: creditapplication.TargetInvoice, ID: id}, PartyID: b.lead,
		DocumentDate: day("2026-05-01"), ReceivableOpening: true})
	_, err := b.recordReceipt().Handle(t.Context(), b.receiptCmd(invoiceLine(id, 1_000)))
	require.ErrorIs(t, err, receivable.ErrOpening)
	var le *settlement.LineError
	require.ErrorAs(t, err, &le)
	require.Equal(t, "target_id", le.Field)
	require.Empty(t, b.receipts.Receipts)
	b.requireNoNumberTaken(t)
}

// A target's refusal decided by an immutable fact (not there, another customer's) outranks every refusal of the
// source's state and every later line: it is answered from the unlocked read, so no money lock is taken.
func TestApplyCredit_ImmutableFactRefusalsComeFirst(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		cmd  func(t *testing.T, b *creditBooks, other string) command.ApplyCreditCommand
		want error
	}{
		"a cancelled receipt, another customer's bill": {
			cmd: func(t *testing.T, b *creditBooks, other string) command.ApplyCreditCommand {
				rc := b.storedReceipt(t, b.lead, nil)
				require.NoError(t, rc.Cancel("entered twice", b.author, b.by, receipt.ForOrder{}, now()))
				return b.applyCmd(creditapplication.SourceReceipt, rc.ID().String(), invoiceLine(b.doc(creditapplication.TargetInvoice, other, 9_000), 1_000))
			},
			want: creditapplication.ErrNotSameParty,
		},
		"a sum over the credit, a missing bill": {
			cmd: func(t *testing.T, b *creditBooks, _ string) command.ApplyCreditCommand {
				rc := b.storedReceipt(t, b.lead, nil)
				return b.applyCmd(creditapplication.SourceReceipt, rc.ID().String(),
					invoiceLine(b.doc(creditapplication.TargetInvoice, b.lead, 99_000), 10_001), invoiceLine(uuid.NewString(), 1))
			},
			want: creditapplication.ErrNotFound,
		},
		"a source dated after the day applied, another customer's bill": {
			cmd: func(t *testing.T, b *creditBooks, other string) command.ApplyCreditCommand {
				rc := b.storedReceipt(t, b.lead, func(in *receipt.NewInput) { in.ReceivedOn = day("2026-05-31") })
				cmd := b.applyCmd(creditapplication.SourceReceipt, rc.ID().String(), invoiceLine(b.doc(creditapplication.TargetInvoice, other, 9_000), 1_000))
				cmd.AppliedOn = day("2026-05-25")
				return cmd
			},
			want: creditapplication.ErrNotSameParty,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newCreditBooks()
			_, err := b.applyCredit().Handle(t.Context(), tc.cmd(t, b, uuid.NewString()))
			require.ErrorIs(t, err, tc.want)
			var le *settlement.LineError
			require.ErrorAs(t, err, &le, "the line's refusal, not the source's")
			require.Equal(t, "target_id", le.Field)
			require.Empty(t, b.money.locked, "decided before the money lock")
			require.Zero(t, b.apps.Batches)
		})
	}
}
