package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/advancerefund"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
)

// RefundAdvanceCommand is the input of POST /receipts/{id}/advance-refunds: pay money on a receipt's account back to
// the customer (an advance refund, RFD-0001).
type RefundAdvanceCommand struct {
	TenantID tenant.ID
	// Author is who refunds it: a member, or LeadKart's operator person inside the company's operator scope.
	Author      creditapplication.Author
	ReceiptID   receipt.ID
	AmountPaise int64
	// Method is how the money was paid back (a payment method, a cheque included; not order_transfer).
	Method           string
	Reference, Notes string
	// RefundedOn is the day the money was paid back (stored as paid_on); zero is the business day, after it is
	// [ErrFutureDate], before the receipt's received_on is creditapplication.ErrAppliedBeforeDocument.
	RefundedOn time.Time
}

// RefundAdvanceResult names the new advance refund and its number (RFD-0001).
type RefundAdvanceResult struct {
	RefundID advancerefund.ID
	Number   string
}

// RefundAdvanceHandler pays back money on a receipt's account in ONE tenant transaction under the customer's money lock
// (P, the lock rules R1-R5 of [MoneyLocker]): the receipt is read without a lock for its customer and its day (facts
// that never change), P is taken, the receipt gives up the amount under its row lock (on account falls, refunded rises),
// the RFD number is taken (a counter, last, R5) and the refund is written with its event. Two writes of one receipt's
// money (a refund, an application) queue on P, so one credit is never both refunded and applied.
type RefundAdvanceHandler struct {
	uow      pg.UnitOfWork
	money    MoneyLocker
	receipts receipt.Repository
	refunds  advancerefund.Repository
	numbers  documentnumber.Allocator
	clock    businessClock
	newID    func() advancerefund.ID
}

// NewRefundAdvanceHandler wires the handler; terms gives the business day, now and newID are required.
func NewRefundAdvanceHandler(uow pg.UnitOfWork, money MoneyLocker, receipts receipt.Repository, refunds advancerefund.Repository,
	numbers documentnumber.Allocator, terms InvoiceTermsReader, now func() time.Time, newID func() advancerefund.ID) RefundAdvanceHandler {
	if uow == nil || money == nil || receipts == nil || refunds == nil || numbers == nil || newID == nil {
		panic("command: NewRefundAdvanceHandler needs the unit of work, the money lock, the receipts, the refunds, the numbers and newID")
	}
	return RefundAdvanceHandler{uow: uow, money: money, receipts: receipts, refunds: refunds, numbers: numbers, clock: newBusinessClock(terms, now),
		newID: newID}
}

// Handle refunds the advance and names the refund and its number. Refusals, the first met answering (a refusal writes
// nothing and takes no number):
//
//  1. [ErrFutureDate]: refunded after the business day;
//  2. from the unlocked read of the receipt, before any lock: receipt.ErrNotFound; advancerefund.ErrInvalid, the refund's
//     own shape (the method, the amount, the author, the reference and notes: [advancerefund.CheckNew]);
//     creditapplication.ErrAppliedBeforeDocument, refunded before the money was received;
//  3. under P, the receipt's credit: creditapplication.ErrSourceNotCredit (cancelled, pending or held for an order),
//     creditapplication.ErrExceedsCredit (more than is on account).
func (h RefundAdvanceHandler) Handle(ctx context.Context, cmd RefundAdvanceCommand) (RefundAdvanceResult, error) {
	if cmd.TenantID == "" {
		return RefundAdvanceResult{}, errors.New("orders refund_advance: tenant id required")
	}
	today, err := h.clock.today(ctx, cmd.TenantID)
	if err != nil {
		return RefundAdvanceResult{}, fmt.Errorf("orders refund_advance: %w", err)
	}
	paidOn, err := notAfter(today, fieldcheck.CalendarDate(cmd.RefundedOn))
	if err != nil {
		return RefundAdvanceResult{}, fmt.Errorf("orders refund_advance: %w", err)
	}
	now := h.clock.now().UTC()
	in := advancerefund.NewInput{ID: h.newID(), TenantID: cmd.TenantID, ReceiptID: cmd.ReceiptID, AmountPaise: cmd.AmountPaise,
		Method: payment.Method(cmd.Method), Reference: cmd.Reference, Notes: cmd.Notes, PaidOn: paidOn, Author: cmd.Author, Now: now}
	var number string
	err = h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		// read here, unlocked, for its customer and its day (neither ever changes); UpdateByID reads it again under P
		seen, err := h.receipts.GetByID(ctx, cmd.TenantID, cmd.ReceiptID)
		if err != nil {
			return err
		}
		in.CustomerLeadID = seen.CustomerLeadID()
		if err := advancerefund.CheckNew(in); err != nil {
			return err
		}
		if paidOn.Before(seen.ReceivedOn()) {
			return fmt.Errorf("%w: refunded on %s, received on %s", creditapplication.ErrAppliedBeforeDocument,
				paidOn.Format(time.DateOnly), seen.ReceivedOn().Format(time.DateOnly))
		}
		if err := h.money.LockMoney(ctx, cmd.TenantID, seen.CustomerLeadID()); err != nil {
			return fmt.Errorf("lock the customer's money: %w", err)
		}
		if err := h.receipts.UpdateByID(ctx, cmd.TenantID, cmd.ReceiptID, func(r *receipt.Receipt) (bool, error) {
			return true, r.Refund(cmd.AmountPaise, now)
		}); err != nil {
			return err
		}
		seq, err := h.numbers.Allocate(ctx, cmd.TenantID, documentnumber.KindRefund)
		if err != nil {
			return fmt.Errorf("allocate the refund's number: %w", err)
		}
		in.NumberSeq = seq
		refund, err := advancerefund.New(in)
		if err != nil {
			return err
		}
		number = refund.Number()
		return h.refunds.Add(ctx, refund)
	})
	if err != nil {
		return RefundAdvanceResult{}, err
	}
	return RefundAdvanceResult{RefundID: in.ID, Number: number}, nil
}
