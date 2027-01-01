package command

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/authorship"
	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/advancerefund"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cancelsettlement"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
)

// The cancel saga's money side (ADR 0086; one aggregate per transaction, owner 2026-12-15): an order is cancelled under
// its own lock and its customer's money lock, with the person's word for the money on it ([CancelOrderHandler]); the
// money moves in its own transaction, under the customer's money lock (P), by orders.order_cancelled.v1, and the outcome
// is recorded once, beside the money it moved ([cancelsettlement.Repository]). Nothing retries a failed settlement and
// nothing else is chosen for the person: they see it on the order and act by hand.

// errRefundBeforeMoney is the settlement's own refusal of a refund dated before money it pays back came in (F18): the
// cancel checked the same, so only money that came in since (it cannot: P is held from the check to the cancel) or a
// clock moved backwards meets it.
var errRefundBeforeMoney = errors.New("orders settle_order_cancellation: the refund is dated before the money")

// SettleOrderCancellationCommand is an order's cancel reaching its money (orders.order_cancelled.v1).
type SettleOrderCancellationCommand struct {
	TenantID tenancy.ID
	OrderID  order.ID
	// PriorState is the state the order was cancelled from: invoiced or dispatched get a cancellation note.
	PriorState order.State
	// Reason is the cancel's; the cancellation note carries it.
	Reason string
	// Money and Refund are the person's word for the money on the order ("" and nil when none was on it).
	Money  order.MoneyChoice
	Refund *order.RefundInstruction
	// By is the membership that cancelled (an operator's session membership included): the documents' creator.
	// OperatorPersonID is LeadKart's operator person when staff cancelled, else "": with By, the settlement's author pair.
	By               memberid.ID
	OperatorPersonID string
}

// author is who cancelled, as the author pair records it: the operator person when staff cancelled, else the member.
func (c SettleOrderCancellationCommand) author() creditapplication.Author {
	if c.OperatorPersonID != "" {
		return creditapplication.Author{OperatorPersonID: c.OperatorPersonID}
	}
	return creditapplication.Author{MembershipID: c.By}
}

// SettleOrderCancellationDeps are what the settlement reads and writes with. Every field is required.
type SettleOrderCancellationDeps struct {
	// Orders answers the order's customer, number and invoice (an unlocked read: none of them changes once cancelled).
	Orders      order.Repository
	Settlements cancelsettlement.Repository
	Receipts    receipt.Repository
	Payments    payment.Repository
	Refunds     advancerefund.Repository
	// Numbers numbers the advance refunds (RFD) and a transfer's receipt (RCT).
	Numbers documentnumber.Allocator
	// OnOrder reads the order's money in the settlement's transaction; Receivables opens an invoice's receivable whose
	// event has not run yet (F4), so an invoiced order is settled on its balance.
	OnOrder     OrderMoneyReader
	Receivables ReceivableRefresher
	// Notes issue the cancellation note.
	Notes MintCreditNoteDeps
	// Terms give the company's business day and offset (a transfer's receipt day, the day money came in).
	Terms InvoiceTermsReader
	// Parties are what a transfer's receipt freezes of the company and the customer.
	Parties      InvoicePartiesReader
	NewPaymentID func() payment.ID
	NewReceiptID func() receipt.ID
	NewRefundID  func() advancerefund.ID
}

// SettleOrderCancellationHandler settles a cancelled order's money in ONE tenant transaction under its customer's money
// lock (P; it never locks the order, R3), once: a settlement already recorded makes a redelivery a no-op. In order:
//
//  1. cancelled from invoiced or dispatched: the cancellation note, crediting what the invoice still stands for less what
//     was written off (billed − credited − written off, F2: a written-off part never becomes credit);
//  2. every receipt still earmarked to the order (pending or held) is released (order_cancelled): it is on account;
//  3. refund: each released receipt's money is refunded (an advance refund, RFD, with the order named); an invoice's
//     credit, max(0, −outstanding), or with no invoice the order's net payments (F16), is a refund payment, by the
//     instruction's method, reference and day;
//  4. keep_as_advance: released receipts are on account already and an invoice's credit is credit to apply already; with
//     no invoice the order's net payments move onto the customer's account by the transfer pair: a transfer_out payment
//     (the order nets to zero) and an order_transfer receipt (RCT, from_order_id set, on account);
//  5. the settlement is recorded, settled, with what was kept and refunded and the author pair.
//
// A domain refusal in the steps (a refund dated before its money, more than a credit) rolls them back; the settlement is
// then recorded failed, with why and zero amounts, in a new transaction under P (F18), which runs again only the steps
// no choice decides (1 and 2: the invoice reversed, the earmarks released). The money stays where that leaves it (a
// released receipt on account, an invoice's credit, the order's payments) for the person to refund or apply by hand;
// nothing retries it.
type SettleOrderCancellationHandler struct {
	uow   pg.UnitOfWork
	money MoneyLocker
	deps  SettleOrderCancellationDeps
	clock businessClock
}

// NewSettleOrderCancellationHandler wires the handler. Every dependency is required.
func NewSettleOrderCancellationHandler(uow pg.UnitOfWork, money MoneyLocker, deps SettleOrderCancellationDeps, now func() time.Time) SettleOrderCancellationHandler {
	if !deps.complete() || uow == nil || money == nil || now == nil {
		panic("command: NewSettleOrderCancellationHandler: every dependency is required")
	}
	return SettleOrderCancellationHandler{uow: uow, money: money, deps: deps, clock: newBusinessClock(deps.Terms, now)}
}

// Handle settles the cancel. A command without its company or order, an order that is not cancelled, or one whose stored cancel request has a
// member that is no uuid, a money choice outside the set or a refund instruction that does not go with it, is order.ErrInvalid; an order that is not there is
// order.ErrNotFound. A failed settlement is a recorded outcome and returns nil (ADR 0086 §2); only an infrastructure
// fault returns an error.
func (h SettleOrderCancellationHandler) Handle(ctx context.Context, cmd SettleOrderCancellationCommand) error {
	if cmd.TenantID == "" || cmd.OrderID == "" {
		return fmt.Errorf("orders settle_order_cancellation: %w: the company and the order are required", order.ErrInvalid)
	}
	o, err := h.deps.Orders.GetByID(ctx, cmd.TenantID, cmd.OrderID)
	if err != nil {
		return fmt.Errorf("orders settle_order_cancellation: %w", err)
	}
	cmd, err = cmd.fromTheOrder(o)
	if err != nil {
		return fmt.Errorf("orders settle_order_cancellation: %w", err)
	}
	if err := checkSettleInput(cmd); err != nil { // the order's stored request, the one source the settlement reads, is what is judged
		return fmt.Errorf("orders settle_order_cancellation: %w", err)
	}
	day, offset, err := h.clock.businessDay(ctx, cmd.TenantID)
	if err != nil {
		return fmt.Errorf("orders settle_order_cancellation: %w", err)
	}
	now := h.clock.now().UTC()
	s := settling{SettleOrderCancellationHandler: h, cmd: cmd, o: o, day: day, offset: offset, now: now}
	if cmd.Money == order.MoneyKeepAsAdvance { // other modules' reads, before the transaction
		if s.parties, err = readParties(ctx, h.deps.Parties, cmd.TenantID, o.CustomerLeadID().String(), day); err != nil {
			return fmt.Errorf("orders settle_order_cancellation: %w", err)
		}
	}
	err = h.inMoneyTx(ctx, cmd, o, s.run)
	if reason, refused := refusalReason(err); refused {
		// the steps no choice decides still run (the invoice is reversed, the earmarks let go, so the money is on account
		// for the person to refund or apply by hand); the money moves none
		err = h.inMoneyTx(ctx, cmd, o, func(ctx context.Context) (*cancelsettlement.Settlement, error) {
			if _, _, err := s.prepare(ctx); err != nil {
				return nil, err
			}
			return cancelsettlement.New(cancelsettlement.NewInput{TenantID: cmd.TenantID, OrderID: cancelsettlement.ID(cmd.OrderID),
				Money: cancelsettlement.MoneyOf(cmd.Money), Outcome: cancelsettlement.Failed, FailureReason: reason, Author: cmd.author(), At: now})
		})
	}
	if err != nil {
		return fmt.Errorf("orders settle_order_cancellation: %w", err)
	}
	return nil
}

// checkSettleInput refuses a malformed event: no company or order, a member that is not a uuid, a money choice outside
// the set, a refund instruction without the choice to refund (or one without its method or day, a method the payments
// do not know, or a reference a payment cannot hold: the cancel refuses each, so only a malformed event carries one).
func checkSettleInput(cmd SettleOrderCancellationCommand) error {
	if cmd.TenantID == "" || cmd.OrderID == "" {
		return fmt.Errorf("%w: the company and the order are required", order.ErrInvalid)
	}
	if err := fieldcheck.UUID(order.ErrInvalid, "cancelled_by_membership_id", cmd.By.String()); err != nil {
		return err
	}
	switch {
	case cmd.Money != "" && !cmd.Money.IsValid():
		return fmt.Errorf("%w: money choice %q", order.ErrInvalid, cmd.Money)
	case (cmd.Refund != nil) != (cmd.Money == order.MoneyRefund):
		return fmt.Errorf("%w: a refund instruction goes with, and only with, the choice to refund", order.ErrInvalid)
	case cmd.Refund != nil && (cmd.Refund.RefundedOn.IsZero() || !refundMethod(cmd.Refund.Method)):
		return fmt.Errorf("%w: a refund names a method that pays money back and its day", order.ErrInvalid)
	case cmd.Refund != nil && checkRefundReferenceText(cmd.Refund.Reference) != nil:
		return fmt.Errorf("%w: the refund's reference is one a payment cannot hold", order.ErrInvalid)
	}
	return nil
}

// refundMethod reports whether m is a way to pay money back: a payment method, not order_transfer.
func refundMethod(m string) bool {
	return payment.Method(m).IsValid() && payment.Method(m) != payment.MethodOrderTransfer
}

// refusalReason names the settlement's failure for a domain refusal of its steps, false for any other error (retried).
//
// A refund payment whose reference another payment took after the cancel read it free (ruling C2; the cancel refuses a
// reference taken already) is refund_duplicate_reference: the unique violation aborted the first transaction, and the
// failed outcome is recorded in a fresh one. Nothing else the settlement writes meets a unique reference: an advance
// refund's reference is not unique, and the transfer's receipt carries the order's number, which its index leaves out.
//
// refund_exceeds_credit is a guard that cannot fire today: every amount the settlement refunds is the cap itself (a
// released receipt's money on account, an invoice's max(0, −outstanding), or the net payments of an order never
// invoiced), read under the money lock it holds, so no step asks for more than the credit. It stays mapped so that a
// later step refunding a chosen amount fails as a recorded outcome, never a retry.
//
// invoicenumber.ErrSeriesFull from the cancellation note is not a recorded outcome, by decision (final review, contract
// Minor 6): the note is a step no choice decides, so the failed path's prepare issues it too and could not record the
// failure; leaving the invoice unreversed to record one would be worse. The note's series prints CN, which fits 16
// characters up to serial 9,999,999 in a financial year, so it does not happen in practice; if it did, the event
// retries, then dead-letters, and the cancellation reads stalled; the dead-letter replay delivers it again (the handler
// is ReplaySafe, re-review N4), and the settlement runs once when it can.
func refusalReason(err error) (cancelsettlement.FailureReason, bool) {
	switch {
	case errors.Is(err, errRefundBeforeMoney), errors.Is(err, creditapplication.ErrAppliedBeforeDocument):
		return cancelsettlement.ReasonRefundDatedBeforeMoney, true
	case errors.Is(err, payment.ErrAlreadyExistsForExternalReference):
		return cancelsettlement.ReasonRefundDuplicateReference, true
	case errors.Is(err, creditapplication.ErrExceedsCredit):
		return cancelsettlement.ReasonRefundExceedsCredit, true
	}
	return "", false
}

// inMoneyTx runs steps in a tenant transaction under the order customer's money lock and records the settlement they
// answer, unless the order's settlement is recorded already (a redelivery, or a racing delivery that won): then nothing.
func (h SettleOrderCancellationHandler) inMoneyTx(ctx context.Context, cmd SettleOrderCancellationCommand, o *order.Order,
	steps func(ctx context.Context) (*cancelsettlement.Settlement, error)) error {
	return h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		if err := h.money.LockMoney(ctx, cmd.TenantID, o.CustomerLeadID().String()); err != nil {
			return fmt.Errorf("lock the customer's money: %w", err)
		}
		_, err := h.deps.Settlements.GetByID(ctx, cmd.TenantID, cancelsettlement.ID(cmd.OrderID))
		switch {
		case err == nil:
			return nil // settled already
		case !errors.Is(err, cancelsettlement.ErrNotFound):
			return fmt.Errorf("read the order's settlement: %w", err)
		}
		s, err := steps(ctx)
		if err != nil {
			return err
		}
		if err := h.deps.Settlements.Add(ctx, s); err != nil {
			return fmt.Errorf("record the settlement: %w", err)
		}
		return nil
	})
}

// settling is one run of the settlement's steps, under P.
type settling struct {
	SettleOrderCancellationHandler
	cmd    SettleOrderCancellationCommand
	o      *order.Order
	day    time.Time
	offset int
	// parties are read only when the money is kept as an advance
	parties invoice.Parties
	now     time.Time
}

// run does the steps and answers the settled outcome: a refund dated before the money is refused first, then the steps
// no choice decides ([settling.prepare]), then the money moves as the person chose.
func (s settling) run(ctx context.Context) (*cancelsettlement.Settlement, error) {
	tid, orderID := s.cmd.TenantID, s.o.ID().String()
	before, released, err := s.prepare(ctx)
	if err != nil {
		return nil, err
	}
	if r := s.cmd.Refund; r != nil && fieldcheck.CalendarDate(r.RefundedOn).Before(newestMoneyOn(before, s.offset)) {
		return nil, fmt.Errorf("%w: refunded on %s", errRefundBeforeMoney, r.RefundedOn.Format(time.DateOnly))
	}
	after, err := s.moneyAfter(ctx)
	if err != nil {
		return nil, err
	}
	in := cancelsettlement.NewInput{TenantID: tid, OrderID: cancelsettlement.ID(orderID), Money: cancelsettlement.MoneyOf(s.cmd.Money),
		Author: s.cmd.author(), At: s.now}
	switch s.cmd.Money {
	case order.MoneyRefund:
		if in.RefundedPaise, err = s.refundAll(ctx, released, after); err != nil {
			return nil, err
		}
	case order.MoneyKeepAsAdvance:
		if in.KeptPaise, err = s.keepAll(ctx, released, after); err != nil {
			return nil, err
		}
	}
	return cancelsettlement.New(in)
}

// prepare runs the steps no choice decides and answers the money as it stood before them and the receipts it released:
// cancelled from invoiced or dispatched, the cancellation note; then every earmarked receipt released (its money on
// account). A failed settlement runs them too, so the invoice is reversed and the money is on account for the person.
func (s settling) prepare(ctx context.Context) (order.MoneyFacts, []*receipt.Receipt, error) {
	before, err := s.deps.OnOrder.GetOrderMoneyFacts(ctx, s.cmd.TenantID, s.o.ID().String(), "")
	if err != nil {
		return order.MoneyFacts{}, nil, fmt.Errorf("read the money on the order: %w", err)
	}
	if s.cmd.PriorState == order.StateInvoiced || s.cmd.PriorState == order.StateDispatched {
		if err := s.cancellationNote(ctx, before.WrittenOffPaise); err != nil {
			return order.MoneyFacts{}, nil, err
		}
	}
	released, err := s.releaseEarmarks(ctx)
	return before, released, err
}

// cancellationNote issues the order's cancellation note under P, crediting what its invoice still stands for less what
// was written off ([creditnote.CancellationCredit]). Nothing is issued when nothing is left, or when the invoice has a
// cancellation note already (one per invoice).
func (s settling) cancellationNote(ctx context.Context, writtenOff int64) error {
	d, tid := s.deps.Notes, s.cmd.TenantID
	inv, err := d.Invoices.GetByID(ctx, tid, invoice.ID(s.o.InvoiceID()))
	if err != nil {
		return fmt.Errorf("read the order's invoice: %w", err)
	}
	existing, err := d.CreditNotes.ListByInvoice(ctx, tid, inv.ID())
	if err != nil {
		return fmt.Errorf("list the invoice's notes: %w", err)
	}
	if slices.ContainsFunc(existing, func(n *creditnote.CreditNote) bool { return n.Kind() == invoicenumber.KindCancellationNote }) {
		return nil
	}
	credit, err := creditnote.CancellationCredit(inv, existing, writtenOff, salesTax)
	if err != nil || len(credit.Lines) == 0 {
		return err
	}
	_, err = issueNoteInTx(ctx, d, MintCreditNoteCommand{TenantID: tid, InvoiceID: inv.ID(), Kind: invoicenumber.KindCancellationNote.String(),
		Reason: cancellationNoteReason(s.cmd.Reason), IssuedByMembership: s.cmd.By,
		IssuedByOperatorPersonID: s.cmd.OperatorPersonID}, inv, existing, credit)
	if err != nil {
		return fmt.Errorf("issue the cancellation note: %w", err)
	}
	return nil
}

// releaseEarmarks releases every receipt still earmarked to the order (pending or held) with order_cancelled, each under
// its row lock, and answers those it released, as they stand (all their money on account). It is the only release of a
// cancelled order's receipts (final money review I2): the order's refusal for its cancel releases nothing, and a later
// answer of the order finds the receipt released and does nothing, so each is refunded or kept once.
func (s settling) releaseEarmarks(ctx context.Context) ([]*receipt.Receipt, error) {
	ids, err := s.deps.Receipts.ListEarmarkedByOrder(ctx, s.cmd.TenantID, s.o.ID().String())
	if err != nil {
		return nil, fmt.Errorf("list the order's earmarked receipts: %w", err)
	}
	var released []*receipt.Receipt
	for _, id := range ids {
		if err := s.deps.Receipts.UpdateByID(ctx, s.cmd.TenantID, id, func(r *receipt.Receipt) (bool, error) {
			moved, err := r.ReleaseEarmark(receipt.ReleaseOrderCancelled, s.now)
			if moved {
				released = append(released, r)
			}
			return moved, err
		}); err != nil {
			return nil, fmt.Errorf("release the receipt %s: %w", id, err)
		}
	}
	return released, nil
}

// moneyAfter reads the order's money once the note is issued and its receipts released. An invoice whose receivable has
// not opened yet (its event is on its way, F4) is opened first, so an invoiced order is settled on its balance.
func (s settling) moneyAfter(ctx context.Context) (order.MoneyFacts, error) {
	tid, orderID := s.cmd.TenantID, s.o.ID().String()
	f, err := s.deps.OnOrder.GetOrderMoneyFacts(ctx, tid, orderID, "")
	if err != nil || !f.Invoiced || f.ReceivableOpen {
		return f, err
	}
	if err := s.deps.Receivables.RefreshReceivable(ctx, tid, s.o.ID()); err != nil {
		return order.MoneyFacts{}, err
	}
	return s.deps.OnOrder.GetOrderMoneyFacts(ctx, tid, orderID, "")
}

// refundAll pays all the money on the order back, by the instruction, and answers how much: each released receipt's
// money on account as an advance refund, and the invoice's credit (or the net payments) as a refund payment.
func (s settling) refundAll(ctx context.Context, released []*receipt.Receipt, after order.MoneyFacts) (int64, error) {
	var total int64
	for _, r := range released {
		amount, err := s.refundAdvance(ctx, r)
		if err != nil {
			return 0, err
		}
		total += amount
	}
	credit, net := order.RefundableOf(after)
	if amount := credit + net; amount > 0 {
		if err := s.refundPayment(ctx, amount); err != nil {
			return 0, err
		}
		total += amount
	}
	return total, nil
}

// refundAdvance refunds the released receipt's money on account, under its row lock, as an advance refund naming the
// order (RFD, numbered after every check, R5), and answers the amount.
func (s settling) refundAdvance(ctx context.Context, r *receipt.Receipt) (int64, error) {
	rf := s.cmd.Refund
	in := advancerefund.NewInput{ID: s.deps.NewRefundID(), TenantID: s.cmd.TenantID, CustomerLeadID: r.CustomerLeadID(), ReceiptID: r.ID(),
		OrderID: s.o.ID().String(), Method: payment.Method(rf.Method), Reference: rf.Reference, PaidOn: rf.RefundedOn, Author: s.cmd.author(),
		Now: s.now}
	if fieldcheck.CalendarDate(rf.RefundedOn).Before(r.ReceivedOn()) {
		return 0, fmt.Errorf("%w: refunded on %s, received on %s", creditapplication.ErrAppliedBeforeDocument,
			rf.RefundedOn.Format(time.DateOnly), r.ReceivedOn().Format(time.DateOnly))
	}
	if err := s.deps.Receipts.UpdateByID(ctx, s.cmd.TenantID, r.ID(), func(x *receipt.Receipt) (bool, error) {
		in.AmountPaise = x.OnAccountPaise()
		if in.AmountPaise == 0 {
			return false, nil
		}
		return true, x.Refund(in.AmountPaise, s.now)
	}); err != nil || in.AmountPaise == 0 {
		return 0, err
	}
	seq, err := s.deps.Numbers.Allocate(ctx, s.cmd.TenantID, documentnumber.KindRefund)
	if err != nil {
		return 0, fmt.Errorf("allocate the refund's number: %w", err)
	}
	in.NumberSeq = seq
	refund, err := advancerefund.New(in)
	if err != nil {
		return 0, err
	}
	if err := s.deps.Refunds.Add(ctx, refund); err != nil {
		return 0, fmt.Errorf("write the advance refund: %w", err)
	}
	return in.AmountPaise, nil
}

// refundPayment writes the order's refund payment of amount, by the instruction: received on its day (never after the
// moment it is recorded), recorded by the member who cancelled.
func (s settling) refundPayment(ctx context.Context, amount int64) error {
	rf := s.cmd.Refund
	p, err := payment.New(payment.NewInput{ID: s.deps.NewPaymentID(), TenantID: s.cmd.TenantID, OrderID: s.o.ID(), Kind: payment.KindRefund,
		Method: payment.Method(rf.Method), AmountPaise: amount, ExternalReference: rf.Reference, ReceivedAt: earlierOf(rf.RefundedOn, s.now),
		RecordedAt: s.now, RecordedByMembership: s.cmd.By})
	if err != nil {
		return err
	}
	if err := s.deps.Payments.Add(ctx, p); err != nil {
		return fmt.Errorf("write the refund payment: %w", err)
	}
	return nil
}

// keepAll keeps all the money on the order with the customer as an advance and answers how much: released receipts are
// on account and an invoice's credit is credit to apply already; with no invoice the net payments move onto the
// customer's account by the transfer pair ([settling.transfer]).
func (s settling) keepAll(ctx context.Context, released []*receipt.Receipt, after order.MoneyFacts) (int64, error) {
	var total int64
	for _, r := range released {
		total += r.OnAccountPaise()
	}
	credit, net := order.RefundableOf(after)
	if net > 0 {
		if err := s.transfer(ctx, net); err != nil {
			return 0, err
		}
	}
	return total + credit + net, nil
}

// transfer moves amount, the order's net payments, onto the customer's account (ruling Q3): a transfer_out payment that
// nets the order to zero, and a receipt by order_transfer, from the order, all on account (RCT, numbered last, R5),
// dated the business day. Its receipt_recorded event carries from_order_id.
func (s settling) transfer(ctx context.Context, amount int64) error {
	out, err := payment.NewTransferOut(payment.NewInput{ID: s.deps.NewPaymentID(), TenantID: s.cmd.TenantID, OrderID: s.o.ID(), AmountPaise: amount,
		ReceivedAt: s.now, RecordedAt: s.now, RecordedByMembership: s.cmd.By})
	if err != nil {
		return err
	}
	if err := s.deps.Payments.Add(ctx, out); err != nil {
		return fmt.Errorf("write the transfer out: %w", err)
	}
	seq, err := s.deps.Numbers.Allocate(ctx, s.cmd.TenantID, documentnumber.KindReceipt)
	if err != nil {
		return fmt.Errorf("allocate the transfer's receipt number: %w", err)
	}
	in, err := receipt.NewTransfer(receipt.TransferInput{ID: s.deps.NewReceiptID(), TenantID: s.cmd.TenantID, NumberSeq: seq,
		CustomerLeadID: s.o.CustomerLeadID().String(), FromOrderID: s.o.ID().String(),
		OrderNumber: documentnumber.Format(documentnumber.KindSalesOrder, s.o.NumberSeq()), AmountPaise: amount, ReceivedOn: s.day, By: authorship.Member(s.cmd.By, s.cmd.author().OperatorPersonID), OperatorPersonID: s.cmd.OperatorPersonID,
		Parties: s.parties, Now: s.now})
	if err != nil {
		return err
	}
	if err := s.deps.Receipts.Add(ctx, in); err != nil {
		return fmt.Errorf("write the transfer's receipt: %w", err)
	}
	return nil
}

// earlierOf is the earlier of two moments.
func earlierOf(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

// complete reports whether every dependency is set.
func (d SettleOrderCancellationDeps) complete() bool {
	for _, dep := range []any{d.Orders, d.Settlements, d.Receipts, d.Payments, d.Refunds, d.Numbers, d.OnOrder, d.Receivables, d.Terms,
		d.Parties, d.Notes.CreditNotes, d.Notes.Invoices, d.Notes.Allocator, d.Notes.Events} {
		if dep == nil {
			return false
		}
	}
	return d.NewPaymentID != nil && d.NewReceiptID != nil && d.NewRefundID != nil && d.Notes.Now != nil && d.Notes.NewCreditNoteID != nil
}

// fromTheOrder is the command as the order's own cancel says it: the money choice, the refund instruction, where it was
// cancelled from and by whom are business facts the order keeps with the cancel, so the settlement of the event and the
// settlement of a retry read the same request (the event may carry it too, but is not the source). An order that is not
// cancelled is no settlement's.
func (c SettleOrderCancellationCommand) fromTheOrder(o *order.Order) (SettleOrderCancellationCommand, error) {
	req, ok := o.CancelRequest()
	if !ok {
		return c, fmt.Errorf("%w: the order is not cancelled", order.ErrInvalid)
	}
	c.PriorState, c.Reason, c.Money, c.Refund, c.By, c.OperatorPersonID = req.PriorState, o.CancellationReason(), o.CancelMoney(), req.Refund,
		req.By, req.OperatorPersonID
	return c, nil
}
