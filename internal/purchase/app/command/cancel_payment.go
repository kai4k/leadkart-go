package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
)

// CancelPaymentCommand is the input of POST /purchase/payments/{id}/cancellations: cancel a payment entered by
// mistake.
type CancelPaymentCommand struct {
	TenantID tenant.ID
	// Author is who cancels it: a member, or LeadKart's operator person inside the company's operator scope.
	Author    creditapplication.Author
	PaymentID payment.ID
	// Reason is why; each live application's reversal carries it too.
	Reason string
	// Today is the company's business day (the port's business clock): the reversals' applied_on.
	Today time.Time
}

// CancelPaymentHandler cancels a supplier payment in ONE tenant transaction under the supplier's money lock
// ([creditSettlement]), the payment locked next: inside the payment's UpdateByID its live applications give their
// amounts back and the payment is cancelled (the payment checks the reason and the author, so every refusal is the
// payment's own), then each target is locked and owes its amount again, then a reversal of each application is
// written with its event. The payment is written once, when its mutator returns, and its Cancelled fact is drained
// then: the outbox holds the bills' facts and the reversals before purchase.payment_cancelled.v1. The payment keeps
// its number; its money no longer counts.
type CancelPaymentHandler struct {
	uow      pg.TenantUnitOfWork
	money    MoneyLocker
	apps     creditapplication.Repository
	payments payment.Repository
	settle   creditSettlement
	now      func() time.Time
	newID    func() creditapplication.ID
}

// NewCancelPaymentHandler wires the handler; now and newID are required.
func NewCancelPaymentHandler(uow pg.TenantUnitOfWork, money MoneyLocker, apps creditapplication.Repository, payments payment.Repository, bills bill.Repository, openings openingpayable.Repository, now func() time.Time, newID func() creditapplication.ID) CancelPaymentHandler {
	if now == nil || newID == nil {
		panic("command: NewCancelPaymentHandler now and newID are required")
	}
	return CancelPaymentHandler{uow: uow, money: money, apps: apps, payments: payments, settle: creditSettlement{bills: bills, openings: openings},
		now: now, newID: newID}
}

// Handle cancels the payment. Refusals: payment.ErrNotFound, payment.ErrAlreadyCancelled, payment.ErrInvalid (the
// reason, the author, no business day). A refusal writes nothing.
func (h CancelPaymentHandler) Handle(ctx context.Context, cmd CancelPaymentCommand) error {
	if err := requireTenant("cancel payment", cmd.TenantID); err != nil {
		return err
	}
	appliedOn, err := businessDate(cmd.Today, payment.ErrInvalid)
	if err != nil {
		return err
	}
	now := h.now()
	return h.uow.WithinTenantTx(ctx, cmd.TenantID.String(), func(ctx context.Context) error {
		// read once to learn whose money lock to take (a payment's supplier never changes)
		seen, err := h.payments.GetByID(ctx, cmd.TenantID, cmd.PaymentID)
		if err != nil {
			return err
		}
		if err := h.money.LockMoney(ctx, cmd.TenantID, seen.SupplierID()); err != nil {
			return err
		}
		return h.payments.UpdateByID(ctx, cmd.TenantID, cmd.PaymentID, func(p *payment.Payment) (bool, error) {
			if p.CancelledAt() != nil {
				return false, fmt.Errorf("%w: %s", payment.ErrAlreadyCancelled, p.ID())
			}
			// read under the supplier's money lock: a reversal of one of its applications queues on the same lock
			live, err := h.apps.ListLiveBySource(ctx, cmd.TenantID, p.ID().String())
			if err != nil {
				return false, err
			}
			for _, a := range live {
				if err := p.RestoreCredit(a.AmountPaise(), now); err != nil {
					return false, err
				}
			}
			if err := p.Cancel(cmd.Reason, cmd.Author, now); err != nil {
				return false, err
			}
			// the targets are settled inside the payment's mutator, so the payment is written once and its fact reaches
			// the outbox last
			if err := h.settle.reverse(ctx, cmd.TenantID, live, now); err != nil {
				return false, err
			}
			// the cancellation checked the reason and the author with the reversals' rules, so these refuse nothing new
			for _, a := range live {
				reversal, err := creditapplication.NewReversal(a, cmd.Reason, cmd.Author, appliedOn, now, h.newID())
				if err != nil {
					return false, err
				}
				if err := h.apps.Add(ctx, reversal); err != nil {
					return false, err
				}
			}
			return true, nil
		})
	})
}
