package command_test

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/settlement"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication/creditapplicationtest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber/documentnumbertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order/ordertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt/receipttest"
)

// creditBooks is one company's customer money for the receipt and apply-credit handlers, over fakes. The business day
// is 2026-06-01 (now() at +05:30).
type creditBooks struct {
	tid      tenant.ID
	lead     string
	by       membership.ID
	author   creditapplication.Author
	money    *fakeMoneyLock
	receipts *receipttest.FakeRepository
	apps     *creditapplicationtest.FakeRepository
	balances *creditapplicationtest.FakeBalances
	numbers  *documentnumbertest.FakeAllocator
}

func newCreditBooks() *creditBooks {
	return &creditBooks{
		tid: tenant.ID(uuid.NewString()), lead: uuid.NewString(), by: membership.ID(uuid.NewString()),
		// an operator person, so the applications' author is told apart from the receipt's creator
		author: creditapplication.Author{OperatorPersonID: uuid.NewString()},
		money:  &fakeMoneyLock{}, receipts: receipttest.NewFakeRepository(), apps: creditapplicationtest.NewFakeRepository(),
		balances: creditapplicationtest.NewFakeBalances(), numbers: documentnumbertest.NewFakeAllocator(),
	}
}

func day(s string) time.Time {
	d, err := time.Parse(time.DateOnly, s)
	if err != nil {
		panic(err)
	}
	return d
}

var businessDay = day("2026-06-01")

func (b *creditBooks) recordReceipt() command.RecordReceiptHandler {
	return command.NewRecordReceiptHandler(fakeUoW{}, b.money, ordertest.NewFakeRepository(), b.receipts, b.apps, b.balances, b.numbers, fakeTerms{days: 30, offset: 330}, now,
		func() receipt.ID { return receipt.ID(uuid.NewString()) }, func() creditapplication.ID { return creditapplication.ID(uuid.NewString()) })
}

func (b *creditBooks) applyCredit() command.ApplyCreditHandler {
	return command.NewApplyCreditHandler(fakeUoW{}, b.money, b.receipts, b.apps, b.balances, fakeTerms{days: 30, offset: 330}, now,
		func() creditapplication.ID { return creditapplication.ID(uuid.NewString()) })
}

// doc puts a document of lead that owes owes (below zero: holds credit), dated 2026-05-01, and returns its id.
func (b *creditBooks) doc(kind creditapplication.TargetKind, lead string, owes int64) string {
	id := uuid.NewString()
	b.balances.Put(creditapplication.Balance{Ref: creditapplication.DocRef{Kind: kind, ID: id}, PartyID: lead, DocumentDate: day("2026-05-01"),
		OutstandingPaise: owes})
	return id
}

// onAccountOpening puts an on-account opening of the customer holding credit and returns its id.
func (b *creditBooks) onAccountOpening(credit int64) string {
	id := uuid.NewString()
	b.balances.Put(creditapplication.Balance{Ref: creditapplication.DocRef{Kind: creditapplication.TargetOpening, ID: id}, PartyID: b.lead,
		DocumentDate: day("2026-04-01"), OutstandingPaise: -credit, OnAccount: true})
	return id
}

// storedReceipt stores a receipt of lead of 10,000 received on 2026-05-20, mutated before it is built.
func (b *creditBooks) storedReceipt(t *testing.T, lead string, mutate func(*receipt.NewInput)) *receipt.Receipt {
	t.Helper()
	in := receipt.NewInput{ID: receipt.ID(uuid.NewString()), TenantID: b.tid, NumberSeq: 99, CustomerLeadID: lead, AmountPaise: 10_000,
		Method: payment.MethodUPI, ReceivedOn: day("2026-05-20"), By: b.by, Now: now()}
	if mutate != nil {
		mutate(&in)
	}
	r, err := receipt.New(in)
	require.NoError(t, err)
	require.NoError(t, b.receipts.Add(t.Context(), r))
	return r
}

func (b *creditBooks) receiptCmd(lines ...creditapplication.Line) command.RecordReceiptCommand {
	return command.RecordReceiptCommand{TenantID: b.tid, By: b.by, Author: b.author, CustomerLeadID: b.lead, AmountPaise: 10_000,
		Method: string(payment.MethodNEFT), Reference: "UTR-1", ReceivedOn: day("2026-05-31"), Applications: lines}
}

func invoiceLine(id string, amount int64) creditapplication.Line {
	return creditapplication.Line{TargetKind: creditapplication.TargetInvoice, TargetID: id, AmountPaise: amount}
}

func openingLine(id string, amount int64) creditapplication.Line {
	return creditapplication.Line{TargetKind: creditapplication.TargetOpening, TargetID: id, AmountPaise: amount}
}

// requireNoNumberTaken is the next receipt number still being the first.
func (b *creditBooks) requireNoNumberTaken(t *testing.T) {
	t.Helper()
	seq, err := b.numbers.Allocate(t.Context(), b.tid, documentnumber.KindReceipt)
	require.NoError(t, err)
	require.EqualValues(t, 1, seq, "no receipt number was taken")
}

// 10,000 received with 6,000 set against an invoice: RCT-0001, 4,000 on account, authored by the command's author, and one batch
// of applications from the receipt, applied on the day received, by the command's author. One money lock, the
// customer's.
func TestRecordReceipt_WithBillsAndOnAccount(t *testing.T) {
	t.Parallel()
	b := newCreditBooks()
	inv := b.doc(creditapplication.TargetInvoice, b.lead, 9_000)

	res, err := b.recordReceipt().Handle(t.Context(), b.receiptCmd(invoiceLine(inv, 6_000)))
	require.NoError(t, err)
	require.Equal(t, "RCT-0001", res.Number)
	r := b.receipts.Receipts[res.ReceiptID]
	require.NotNil(t, r)
	require.EqualValues(t, 10_000, r.AmountPaise())
	require.EqualValues(t, 4_000, r.OnAccountPaise())
	require.Equal(t, b.author, r.CreatedBy(), "the command's author: staff recorded it, so there is no membership author (b.by only numbers it)")
	require.Equal(t, day("2026-05-31"), r.ReceivedOn())
	require.Equal(t, receipt.EarmarkNone, r.Earmark())

	require.Equal(t, 1, b.apps.Batches)
	require.Len(t, b.apps.Rows, 1)
	for _, a := range b.apps.Rows {
		require.Equal(t, creditapplication.SourceReceipt, a.SourceKind())
		require.Equal(t, res.ReceiptID.String(), a.SourceID())
		require.Equal(t, b.lead, a.PartyID())
		require.Equal(t, inv, a.TargetID())
		require.EqualValues(t, 6_000, a.AmountPaise())
		require.Equal(t, day("2026-05-31"), a.AppliedOn())
		require.Equal(t, b.author, a.Author())
	}
	require.Equal(t, []string{b.lead}, b.money.locked)
}

// A receipt with no bills is an advance: all of it on account, no applications and no balance read. A receipt with no
// date is received on the business day.
func TestRecordReceipt_NoBillsIsAnAdvance(t *testing.T) {
	t.Parallel()
	b := newCreditBooks()
	cmd := b.receiptCmd()
	cmd.ReceivedOn = time.Time{}
	cmd.Author = creditapplication.Author{} // no applications, no author needed

	res, err := b.recordReceipt().Handle(t.Context(), cmd)
	require.NoError(t, err)
	require.Equal(t, "RCT-0001", res.Number)
	r := b.receipts.Receipts[res.ReceiptID]
	require.EqualValues(t, 10_000, r.OnAccountPaise())
	require.Equal(t, businessDay, r.ReceivedOn())
	require.Zero(t, b.apps.Batches)
	require.Zero(t, b.balances.Reads)
	require.Equal(t, []string{b.lead}, b.money.locked)
}

// A refused line writes nothing and takes no receipt number (F22). What an unlocked read of a document's customer
// decides (another customer's bill, a bill that is not there) is refused before the money lock.
func TestRecordReceipt_RefusedLineWritesNothing(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		line   func(b *creditBooks) creditapplication.Line
		field  string
		want   error
		locked bool
	}{
		"more than the bill owes": {
			line: func(b *creditBooks) creditapplication.Line {
				return invoiceLine(b.doc(creditapplication.TargetInvoice, b.lead, 5_000), 6_000)
			},
			field: "amount_paise", want: creditapplication.ErrExceedsOutstanding, locked: true,
		},
		"a bill that owes nothing": {
			line: func(b *creditBooks) creditapplication.Line {
				return invoiceLine(b.doc(creditapplication.TargetInvoice, b.lead, 0), 1_000)
			},
			field: "target_id", want: creditapplication.ErrTargetNotOpen, locked: true,
		},
		"another customer's bill": {
			line: func(b *creditBooks) creditapplication.Line {
				return invoiceLine(b.doc(creditapplication.TargetInvoice, uuid.NewString(), 9_000), 1_000)
			},
			field: "target_id", want: creditapplication.ErrNotSameParty,
		},
		"a bill that is not there": {
			line:  func(*creditBooks) creditapplication.Line { return openingLine(uuid.NewString(), 1_000) },
			field: "target_id", want: creditapplication.ErrNotFound,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newCreditBooks()
			ok := b.doc(creditapplication.TargetInvoice, b.lead, 9_000)
			_, err := b.recordReceipt().Handle(t.Context(), b.receiptCmd(invoiceLine(ok, 1_000), tc.line(b)))
			require.ErrorIs(t, err, tc.want)
			var le *settlement.LineError
			require.ErrorAs(t, err, &le)
			require.Equal(t, 1, le.Index)
			require.Equal(t, tc.field, le.Field)
			require.Empty(t, b.receipts.Receipts)
			require.Zero(t, b.apps.Batches)
			b.requireNoNumberTaken(t)
			if tc.locked {
				require.Equal(t, []string{b.lead}, b.money.locked)
			} else {
				require.Empty(t, b.money.locked, "refused from the unlocked read, before the money lock")
			}
		})
	}
}

// A cheque is logged in the cheque register, never recorded as a receipt; an order transfer is the cancel settlement's
// alone. Neither writes anything, takes the money lock or a number.
func TestRecordReceipt_ChequeGoesToTheRegister(t *testing.T) {
	t.Parallel()
	for method, want := range map[payment.Method]error{
		payment.MethodCheque:        receipt.ErrChequeUseRegister,
		payment.MethodOrderTransfer: receipt.ErrTransferBySettlementOnly,
	} {
		t.Run(string(method), func(t *testing.T) {
			t.Parallel()
			b := newCreditBooks()
			cmd := b.receiptCmd(invoiceLine(b.doc(creditapplication.TargetInvoice, b.lead, 9_000), 1_000))
			cmd.Method = string(method)
			_, err := b.recordReceipt().Handle(t.Context(), cmd)
			require.ErrorIs(t, err, want)
			b.requireNothingTouched(t)
		})
	}
}

// requireNothingTouched is a refusal decided by the command alone: no receipt, no batch, no balance read, no money lock
// and no receipt number.
func (b *creditBooks) requireNothingTouched(t *testing.T) {
	t.Helper()
	require.Empty(t, b.receipts.Receipts)
	require.Zero(t, b.apps.Batches)
	require.Zero(t, b.balances.Reads, "no balance read")
	require.Empty(t, b.money.locked, "refused before the money lock")
	b.requireNoNumberTaken(t)
}

// The receipt's own refusals are decided by the command alone, so they come before the money lock and the number
// (receipt.CheckNew): no amount, a malformed customer, a reference or notes too long, applications above the amount.
func TestRecordReceipt_OwnRefusalsTakeNoLockAndNoNumber(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		mutate func(b *creditBooks, cmd *command.RecordReceiptCommand)
		want   error
	}{
		"no amount": {func(_ *creditBooks, cmd *command.RecordReceiptCommand) { cmd.AmountPaise = 0 }, receipt.ErrInvalid},
		"a malformed customer": {
			func(_ *creditBooks, cmd *command.RecordReceiptCommand) { cmd.CustomerLeadID = "lead-7" }, receipt.ErrInvalid,
		},
		"a reference too long": {
			func(_ *creditBooks, cmd *command.RecordReceiptCommand) {
				cmd.Reference = strings.Repeat("r", receipt.MaxReferenceChars+1)
			}, receipt.ErrInvalid,
		},
		"notes too long": {
			func(_ *creditBooks, cmd *command.RecordReceiptCommand) {
				cmd.Notes = strings.Repeat("n", receipt.MaxNotesChars+1)
			},
			receipt.ErrInvalid,
		},
		"applications above the amount": {
			func(b *creditBooks, cmd *command.RecordReceiptCommand) {
				cmd.Applications = []creditapplication.Line{invoiceLine(b.doc(creditapplication.TargetInvoice, b.lead, 90_000), 10_001)}
			}, receipt.ErrInvalid,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newCreditBooks()
			cmd := b.receiptCmd()
			tc.mutate(b, &cmd)
			_, err := b.recordReceipt().Handle(t.Context(), cmd)
			require.ErrorIs(t, err, tc.want)
			b.requireNothingTouched(t)
		})
	}
}

// Money is never received after the business day: ErrFutureDate (422 date_in_future on received_on), before any lock.
// The business day itself is fine.
func TestRecordReceipt_DateInTheFuture(t *testing.T) {
	t.Parallel()
	b := newCreditBooks()
	cmd := b.receiptCmd()
	cmd.ReceivedOn = day("2026-06-02")
	_, err := b.recordReceipt().Handle(t.Context(), cmd)
	require.ErrorIs(t, err, command.ErrFutureDate)
	require.Empty(t, b.receipts.Receipts)
	require.Empty(t, b.money.locked)
	b.requireNoNumberTaken(t)

	cmd.ReceivedOn = businessDay
	_, err = b.recordReceipt().Handle(t.Context(), cmd)
	require.NoError(t, err)
}

// A bill of another customer is refused from the unlocked read, before a duplicate reference (which only the receipt's
// insert finds, after the number): the line's refusal, no lock, no number.
func TestRecordReceipt_AnotherCustomersBillOutranksADuplicateReference(t *testing.T) {
	t.Parallel()
	b := newCreditBooks()
	b.storedReceipt(t, b.lead, func(in *receipt.NewInput) { in.Reference = "UTR-1" })
	cmd := b.receiptCmd(invoiceLine(b.doc(creditapplication.TargetInvoice, uuid.NewString(), 9_000), 1_000))
	_, err := b.recordReceipt().Handle(t.Context(), cmd)
	require.ErrorIs(t, err, creditapplication.ErrNotSameParty)
	require.NotErrorIs(t, err, receipt.ErrDuplicateReference)
	require.Len(t, b.receipts.Receipts, 1, "only the stored one")
	require.Zero(t, b.apps.Batches)
	require.Empty(t, b.money.locked, "decided before the money lock")
	b.requireNoNumberTaken(t)
}
