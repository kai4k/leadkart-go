package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/advancerefund"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
)

// ReverseAdvanceRefundCommand is the input of POST /advance-refunds/{id}/reversals: undo a refund paid by mistake with a
// reversing row (ruling Q6). Its day is the company's business day.
type ReverseAdvanceRefundCommand struct {
	TenantID tenant.ID
	// Author is who undoes it: a member, or LeadKart's operator person inside the company's operator scope.
	Author          creditapplication.Author
	AdvanceRefundID advancerefund.ID
	// Reason is why (1 to advancerefund.MaxReasonChars characters once trimmed).
	Reason string
}

// ReverseAdvanceRefundHandler undoes an advance refund in ONE tenant transaction under the customer's money lock, in the
// application reversal's shape (Q6): the refund is read without a lock for its customer, P is taken, the refund is read
// again under P, the reversal is made (dated the business day), the receipt's refunded money goes back on account under
// its row lock, and the reversal is written with its event.
type ReverseAdvanceRefundHandler struct {
	uow      pg.UnitOfWork
	money    MoneyLocker
	receipts receipt.Repository
	refunds  advancerefund.Repository
	clock    businessClock
	newID    func() advancerefund.ID
}

// NewReverseAdvanceRefundHandler wires the handler; terms gives the business day, now and newID are required.
func NewReverseAdvanceRefundHandler(uow pg.UnitOfWork, money MoneyLocker, receipts receipt.Repository, refunds advancerefund.Repository,
	terms InvoiceTermsReader, now func() time.Time, newID func() advancerefund.ID) ReverseAdvanceRefundHandler {
	if uow == nil || money == nil || receipts == nil || refunds == nil || newID == nil {
		panic("command: NewReverseAdvanceRefundHandler needs the unit of work, the money lock, the receipts, the refunds and newID")
	}
	return ReverseAdvanceRefundHandler{uow: uow, money: money, receipts: receipts, refunds: refunds, clock: newBusinessClock(terms, now), newID: newID}
}

// Handle undoes the refund and names its receipt. Refusals (a refusal writes nothing): advancerefund.ErrNotFound (404
// advance_refund_not_found, before any lock), advancerefund.ErrNotReversible (409 reversal_not_reversible: it is a
// reversal), advancerefund.ErrAlreadyReversed (409 already_reversed, also when one committed while this write waited for
// P: the unique key on reverses_id is the backstop), advancerefund.ErrInvalid (the reason, the author).
func (h ReverseAdvanceRefundHandler) Handle(ctx context.Context, cmd ReverseAdvanceRefundCommand) (receipt.ID, error) {
	if cmd.TenantID == "" {
		return "", errors.New("orders reverse_advance_refund: tenant id required")
	}
	today, err := h.clock.today(ctx, cmd.TenantID)
	if err != nil {
		return "", fmt.Errorf("orders reverse_advance_refund: %w", err)
	}
	now := h.clock.now().UTC()
	var receiptID receipt.ID
	err = h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		seen, err := h.refunds.GetByID(ctx, cmd.TenantID, cmd.AdvanceRefundID)
		if err != nil {
			return err
		}
		if err := h.money.LockMoney(ctx, cmd.TenantID, seen.CustomerLeadID()); err != nil {
			return fmt.Errorf("lock the customer's money: %w", err)
		}
		of, err := h.refunds.GetByID(ctx, cmd.TenantID, cmd.AdvanceRefundID)
		if err != nil {
			return err
		}
		reversal, err := advancerefund.NewReversal(of, cmd.Reason, cmd.Author, today, now, h.newID())
		if err != nil {
			return err
		}
		receiptID = of.ReceiptID()
		if err := h.receipts.UpdateByID(ctx, cmd.TenantID, of.ReceiptID(), func(r *receipt.Receipt) (bool, error) {
			return true, r.RestoreRefund(of.AmountPaise(), now)
		}); err != nil {
			return fmt.Errorf("put the refunded money back on account: %w", err)
		}
		return h.refunds.Add(ctx, reversal)
	})
	if err != nil {
		return "", err
	}
	return receiptID, nil
}
