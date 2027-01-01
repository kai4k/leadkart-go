//go:build integration

// arch-test:no-timeout-needed — per-test clone database; RequireQueued bounds every wait, and each holder is released.
// arch-test:sql-contract — recording a receipt and applying credit on real Postgres under the customer's money lock:
// the receipt, its number, the applications and the receivables they move commit or roll back together, and two
// writers of one customer's credit queue.

package adapters_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/settlement"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice/invoicetest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receivable"
)

func newApplicationID() creditapplication.ID { return creditapplication.ID(uuid.NewString()) }

func (b moneyBooks) recordReceipt() command.RecordReceiptHandler {
	return command.NewRecordReceiptHandler(b.tx, b.accounts(), adapters.NewOrderRepository(b.pool, b.tx), b.receipts(), b.applications(), adapters.NewCreditBalances(b.pool, b.tx),
		adapters.NewDocumentNumberAllocator(b.pool), invoicetest.Parties{}, adapters.NewPolicyReplicaRepository(b.pool, b.tx), time.Now,
		func() receipt.ID { return receipt.ID(uuid.NewString()) }, newApplicationID)
}

// singleReadSettlement is what GET /orders/receivables/{invoiceId} answers of a bill's settlement.
type singleReadSettlement struct{ appliedIn, appliedOut, outstanding, creditToApply int64 }

// requireSingleReadAddsUp reads one invoice's receivable as the single read does (ReceivableStore.Get): the applied
// columns, the stored outstanding and the customer's credit to apply are want, and the row adds up (billed - received -
// credited - written off + charges - applied in + applied out = outstanding), as the list's rows do.
func requireSingleReadAddsUp(t *testing.T, b moneyBooks, invoiceID string, want singleReadSettlement) {
	t.Helper()
	got, err := adapters.NewReceivableStore(b.pool, b.tx).Get(b.ctx, b.tid, invoiceID)
	require.NoError(t, err)
	require.Equal(t, want, singleReadSettlement{
		appliedIn: got.AppliedInPaise, appliedOut: got.AppliedOutPaise, outstanding: got.OutstandingPaise, creditToApply: got.CustomerCreditToApplyPaise,
	})
	require.Equal(t, got.OutstandingPaise, got.BilledPaise-got.ReceivedPaise-got.CreditedPaise-got.WrittenOffPaise+got.ChargesPaise-
		got.AppliedInPaise+got.AppliedOutPaise, "the single read adds up")
}

func (b moneyBooks) applyCredit(uow pg.UnitOfWork) command.ApplyCreditHandler {
	return command.NewApplyCreditHandler(uow, b.accounts(), b.receipts(), b.applications(), adapters.NewCreditBalances(b.pool, b.tx),
		adapters.NewPolicyReplicaRepository(b.pool, b.tx), time.Now, newApplicationID)
}

func toInvoice(inv *invoice.Invoice, amount int64) creditapplication.Line {
	return creditapplication.Line{TargetKind: creditapplication.TargetInvoice, TargetID: inv.ID().String(), AmountPaise: amount}
}

// A receipt of 10,000 with 6,000 set against an invoice: RCT-0001 with 4,000 on account, and the invoice's receivable
// has 6,000 applied in. A line over its bill is refused before the number is taken. The one refusal that follows the
// number, a duplicate reference (the company's unique index), rolls the whole write back, its number included (F22):
// nothing of it lands, and the next receipt is RCT-0002.
func TestRecordReceipt_AppliesAtEntryOnRealBooks(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	_, inv := b.invoicedAndOpen(lead)
	billed := b.receivableOf(inv.ID().String()).outstanding
	cmd := command.RecordReceiptCommand{TenantID: b.tid, By: b.actor, Author: creditapplication.Author{MembershipID: b.actor},
		CustomerLeadID: lead, AmountPaise: 10_000, Method: string(payment.MethodUPI), Reference: "UTR-" + uuid.NewString()[:8]}

	over := cmd
	over.AmountPaise, over.Applications = billed+1, []creditapplication.Line{toInvoice(inv, billed+1)} // within the receipt, over the bill
	_, err := b.recordReceipt().Handle(b.ctx, over)
	require.ErrorIs(t, err, creditapplication.ErrExceedsOutstanding)
	var le *settlement.LineError
	require.ErrorAs(t, err, &le)

	cmd.Applications = []creditapplication.Line{toInvoice(inv, 6_000)}
	res, err := b.recordReceipt().Handle(b.ctx, cmd)
	require.NoError(t, err)
	require.Equal(t, "RCT-0001", res.Number, "the refused receipt took no number")
	got, err := b.receipts().GetByID(b.ctx, b.tid, res.ReceiptID)
	require.NoError(t, err)
	require.EqualValues(t, 4_000, got.OnAccountPaise())
	require.Equal(t, creditapplication.Author{MembershipID: b.actor}, got.CreatedBy())
	require.Equal(t, receivableColumns{appliedIn: tokenPaise + 6_000, outstanding: billed - 6_000}, b.receivableOf(inv.ID().String()))
	requireSingleReadAddsUp(t, b, inv.ID().String(), singleReadSettlement{appliedIn: tokenPaise + 6_000, outstanding: billed - 6_000, creditToApply: 4_000})
	live, err := b.applications().ListLiveBySource(b.ctx, b.tid, res.ReceiptID.String())
	require.NoError(t, err)
	require.Len(t, live, 1)

	dup := cmd // the same reference, its number taken before the unique index refuses it
	dup.Applications = []creditapplication.Line{toInvoice(inv, 1_000)}
	_, err = b.recordReceipt().Handle(b.ctx, dup)
	require.ErrorIs(t, err, receipt.ErrDuplicateReference)
	require.Equal(t, receivableColumns{appliedIn: tokenPaise + 6_000, outstanding: billed - 6_000}, b.receivableOf(inv.ID().String()),
		"the duplicate's application rolled back with it")

	next := cmd
	next.Reference, next.Applications = "UTR-"+uuid.NewString()[:8], nil
	res, err = b.recordReceipt().Handle(b.ctx, next)
	require.NoError(t, err)
	require.Equal(t, "RCT-0002", res.Number, "the duplicate's number rolled back")
}

// An invoice paid in full by cheque, then given a credit note, owes less than nothing: its credit is a source. Applied
// to the customer's other invoice, the source's receivable has it applied out and owes 0; the target's applied in.
func TestApplyCredit_OverpaidInvoiceIsASource(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	o, paid := b.invoicedAndOpen(lead)
	billed := b.receivableOf(paid.ID().String()).outstanding
	id := b.chequeOf(lead, true, billed, o)
	require.NoError(t, b.clearCheque(b.tx).Handle(b.ctx, command.ClearChequeCommand{TenantID: b.tid, ChequeID: id, By: b.actor}))
	_, err := b.mintCreditNote(b.tx).Handle(b.ctx, b.creditNoteOn(paid))
	require.NoError(t, err)
	overpaid := b.receivableOf(paid.ID().String())
	require.Negative(t, overpaid.outstanding, "the paid invoice's credit note leaves it owing less than nothing")
	credit := -overpaid.outstanding

	_, other := b.invoicedAndOpen(lead)
	owed := b.receivableOf(other.ID().String()).outstanding
	got, err := b.applyCredit(b.tx).Handle(b.ctx, command.ApplyCreditCommand{TenantID: b.tid, Author: creditapplication.Author{MembershipID: b.actor},
		PartyID: lead, SourceKind: creditapplication.SourceInvoice, SourceID: paid.ID().String(), Lines: []creditapplication.Line{toInvoice(other, credit)}})
	require.NoError(t, err)
	require.Equal(t, command.SourceRef{Kind: creditapplication.SourceInvoice, ID: paid.ID().String()}, got)
	require.Equal(t, receivableColumns{received: billed, appliedIn: tokenPaise, appliedOut: credit, outstanding: 0}, b.receivableOf(paid.ID().String()))
	require.Equal(t, receivableColumns{appliedIn: tokenPaise + credit, outstanding: owed - credit}, b.receivableOf(other.ID().String()))

	_, err = b.applyCredit(b.tx).Handle(b.ctx, command.ApplyCreditCommand{TenantID: b.tid, Author: creditapplication.Author{MembershipID: b.actor},
		PartyID: lead, SourceKind: creditapplication.SourceInvoice, SourceID: paid.ID().String(), Lines: []creditapplication.Line{toInvoice(other, 1)}})
	require.ErrorIs(t, err, creditapplication.ErrSourceNotCredit, "the invoice's credit is spent")
}

// Two applies of 6,000 from one receipt's 10,000 on account, to two invoices: the second queues on the customer's
// money lock behind the first, then reads the receipt as the first left it and is refused exceeds_credit. Nothing of
// the refused write lands.
func TestApplyCredit_ConcurrentWritersOfOneReceiptQueue(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	_, inv1 := b.invoicedAndOpen(lead)
	_, inv2 := b.invoicedAndOpen(lead)
	owed2 := b.receivableOf(inv2.ID().String()).outstanding
	rc := b.newReceipt(lead, nil)
	b.addReceipt(rc)
	apply := func(uow pg.UnitOfWork, inv *invoice.Invoice) error {
		_, err := b.applyCredit(uow).Handle(b.ctx, command.ApplyCreditCommand{TenantID: b.tid, Author: creditapplication.Author{MembershipID: b.actor},
			PartyID: lead, SourceKind: creditapplication.SourceReceipt, SourceID: rc.ID().String(), Lines: []creditapplication.Line{toInvoice(inv, 6_000)}})
		return err
	}

	queued, errFirst, errSecond := pair(t, b, advisoryWait, func(uow pg.UnitOfWork) error { return apply(uow, inv1) },
		func() error { return apply(b.tx, inv2) })
	require.False(t, pg.IsDeadlock(errFirst))
	require.False(t, pg.IsDeadlock(errSecond))
	require.NoError(t, queued, "the second writer queues behind the first on the customer's money lock")
	require.NoError(t, errFirst)
	require.ErrorIs(t, errSecond, creditapplication.ErrExceedsCredit)

	got, err := b.receipts().GetByID(b.ctx, b.tid, rc.ID())
	require.NoError(t, err)
	require.EqualValues(t, 4_000, got.OnAccountPaise())
	live, err := b.applications().ListLiveBySource(b.ctx, b.tid, rc.ID().String())
	require.NoError(t, err)
	require.Len(t, live, 1)
	require.Equal(t, inv1.ID().String(), live[0].TargetID())
	require.Equal(t, receivableColumns{appliedIn: tokenPaise, outstanding: owed2}, b.receivableOf(inv2.ID().String()))
}

// An invoice issued whose receivable has not opened yet (its money step not run) is refused receivable_opening, never
// "not found": as a target on its line, and as a source. Once its receivable opens, the same apply goes through.
func TestApplyCredit_AnInvoiceStillOpeningOnRealBooks(t *testing.T) {
	t.Parallel()
	b := newMoneyBooks(t)
	lead := uuid.NewString()
	o, issued := b.invoiced(lead)
	credit := postOnAccount(t, b, lead, -5_000)
	author := creditapplication.Author{MembershipID: b.actor}

	toIssued := command.ApplyCreditCommand{TenantID: b.tid, Author: author, PartyID: lead, SourceKind: creditapplication.SourceOpening,
		SourceID: credit, Lines: []creditapplication.Line{toInvoice(issued, 1_000)}}
	_, err := b.applyCredit(b.tx).Handle(b.ctx, toIssued)
	require.ErrorIs(t, err, receivable.ErrOpening)
	var le *settlement.LineError
	require.ErrorAs(t, err, &le)
	require.Equal(t, "target_id", le.Field)

	_, other := b.invoicedAndOpen(lead)
	_, err = b.applyCredit(b.tx).Handle(b.ctx, command.ApplyCreditCommand{TenantID: b.tid, Author: author, PartyID: lead,
		SourceKind: creditapplication.SourceInvoice, SourceID: issued.ID().String(), Lines: []creditapplication.Line{toInvoice(other, 1_000)}})
	require.ErrorIs(t, err, receivable.ErrOpening)
	require.NotErrorAs(t, err, &le, "the source's refusal")

	require.NoError(t, b.openReceivable(b.tx, o, issued))
	_, err = b.applyCredit(b.tx).Handle(b.ctx, toIssued)
	require.NoError(t, err)
	require.EqualValues(t, tokenPaise+1_000, b.receivableOf(issued.ID().String()).appliedIn, "its held token, applied by its money step, and the line")
}

// One write reads the company's policy once (its business day, and the business day an invoice is dated by): the
// unlocked read of the documents' customers and the read under the money lock take the offset from it, and neither
// reads the policy again.
func TestApplyCredit_ReadsThePolicyOncePerWrite(t *testing.T) {
	t.Parallel()
	b, counter := tracedMoneyBooks(t)
	lead := uuid.NewString()
	_, inv := b.invoicedAndOpen(lead)
	credit := postOnAccount(t, b, lead, -5_000)
	author := creditapplication.Author{MembershipID: b.actor}

	counter.Reset()
	_, err := b.applyCredit(b.tx).Handle(b.ctx, command.ApplyCreditCommand{TenantID: b.tid, Author: author, PartyID: lead,
		SourceKind: creditapplication.SourceOpening, SourceID: credit, Lines: []creditapplication.Line{toInvoice(inv, 1_000)}})
	require.NoError(t, err)
	counts := counter.Counts()
	require.Equal(t, 1, counts["GetPolicyReplica"], "apply credit")
	require.Equal(t, 2, counts["ListCreditBalances"], "the customers before the lock, the balances under it")

	counter.Reset()
	_, err = b.recordReceipt().Handle(b.ctx, command.RecordReceiptCommand{TenantID: b.tid, By: b.actor, Author: author, CustomerLeadID: lead,
		AmountPaise: 1_000, Method: string(payment.MethodUPI), Applications: []creditapplication.Line{toInvoice(inv, 1_000)}})
	require.NoError(t, err)
	require.Equal(t, 1, counter.Counts()["GetPolicyReplica"], "record receipt")
}

// Two writers set credit against one invoice at once, one from an opening credit and one from a receipt: the second queues on the
// customer's money lock behind the first, then reads the invoice as the first left it. Asking more than is left is
// exceeds_outstanding and lands nothing; asking what is left settles the invoice to 0. Nothing but the lock keeps an
// invoice from being over-applied (its outstanding may go below zero by design).
func TestApplyCredit_ConcurrentWritersOfOneTargetQueue(t *testing.T) {
	t.Parallel()
	for name, second := range map[string]int64{"more than is left": 50_000, "what is left": 0} {
		// arch-test:serial — each pair holds a lock while RequireQueued watches it
		t.Run(name, func(t *testing.T) {
			b := newMoneyBooks(t)
			lead := uuid.NewString()
			_, inv := b.invoicedAndOpen(lead)
			owed := b.receivableOf(inv.ID().String()).outstanding
			left := owed - 50_000
			ask := second
			if ask == 0 {
				ask = left
			}
			credit := postOnAccount(t, b, lead, -60_000)
			rc := b.newReceipt(lead, func(in *receipt.NewInput) { in.AmountPaise = 60_000 })
			b.addReceipt(rc)
			apply := func(uow pg.UnitOfWork, kind creditapplication.SourceKind, source string, amount int64) error {
				_, err := b.applyCredit(uow).Handle(b.ctx, command.ApplyCreditCommand{TenantID: b.tid, Author: creditapplication.Author{MembershipID: b.actor},
					PartyID: lead, SourceKind: kind, SourceID: source, Lines: []creditapplication.Line{toInvoice(inv, amount)}})
				return err
			}

			queued, errFirst, errSecond := pair(t, b, advisoryWait,
				func(uow pg.UnitOfWork) error { return apply(uow, creditapplication.SourceOpening, credit, 50_000) },
				func() error { return apply(b.tx, creditapplication.SourceReceipt, rc.ID().String(), ask) })
			require.False(t, pg.IsDeadlock(errFirst))
			require.False(t, pg.IsDeadlock(errSecond))
			require.NoError(t, queued, "the second writer queues behind the first on the customer's money lock")
			require.NoError(t, errFirst)
			if ask > left {
				require.ErrorIs(t, errSecond, creditapplication.ErrExceedsOutstanding)
				require.Equal(t, receivableColumns{appliedIn: tokenPaise + 50_000, outstanding: left}, b.receivableOf(inv.ID().String()))
				require.EqualValues(t, 60_000, b.onAccountOf(rc), "the refused source untouched")
				return
			}
			require.NoError(t, errSecond)
			require.Equal(t, receivableColumns{appliedIn: tokenPaise + owed, outstanding: 0}, b.receivableOf(inv.ID().String()))
			require.EqualValues(t, 60_000-left, b.onAccountOf(rc))
		})
	}
}

func (b moneyBooks) onAccountOf(r *receipt.Receipt) int64 {
	b.t.Helper()
	got, err := b.receipts().GetByID(b.ctx, b.tid, r.ID())
	require.NoError(b.t, err)
	return got.OnAccountPaise()
}
