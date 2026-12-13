package command

import (
	"context"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
)

// ApplyAdvanceCommand is the input of POST /purchase/payments/{id}/allocations: money a payment holds on
// account (an advance) set against later bills or opening payables of the same supplier (Tally's Agst Ref from On Account).
type ApplyAdvanceCommand struct {
	TenantID    tenant.ID
	PaymentID   payment.ID
	Allocations []payment.Allocation
}

// ApplyAdvanceResult is empty: the answer is the payment, read by the caller (ADR 0074).
type ApplyAdvanceResult struct{}

// ApplyAdvanceHandler applies an advance: ONE tenant transaction, the payment locked first (its
// on-account amount is the guard), then each bill and opening payable in the settlement order (the lock
// order of every payment write), each allocation at most what it still owes; a held bill takes none.
type ApplyAdvanceHandler struct {
	uow      pg.TenantUnitOfWork
	payments payment.Repository
	bills    bill.Repository
	openings openingpayable.Repository
	now      func() time.Time
}

// NewApplyAdvanceHandler wires the handler; now is required.
func NewApplyAdvanceHandler(uow pg.TenantUnitOfWork, payments payment.Repository, bills bill.Repository, openings openingpayable.Repository, now func() time.Time) ApplyAdvanceHandler {
	if now == nil {
		panic("purchase: now is required")
	}
	return ApplyAdvanceHandler{uow: uow, payments: payments, bills: bills, openings: openings, now: now}
}

// Handle applies the advance. Refusals: payment.ErrNotFound, payment.ErrInvalid,
// payment.ErrExceedsOnAccount, bill.ErrNotFound, openingpayable.ErrNotFound, ErrBillNotOfSupplier,
// bill.ErrNeedsReview, bill.ErrExceedsOutstanding, openingpayable.ErrExceedsOutstanding. On any error nothing is written.
func (h ApplyAdvanceHandler) Handle(ctx context.Context, cmd ApplyAdvanceCommand) (ApplyAdvanceResult, error) {
	if err := requireTenant("apply advance", cmd.TenantID); err != nil {
		return ApplyAdvanceResult{}, err
	}
	now := h.now()
	err := h.uow.WithinTenantTx(ctx, cmd.TenantID.String(), func(ctx context.Context) error {
		var supplierID string
		err := h.payments.UpdateByID(ctx, cmd.TenantID, cmd.PaymentID, func(p *payment.Payment) (bool, error) {
			supplierID = p.SupplierID()
			merr := p.ApplyAdvance(cmd.Allocations, now)
			return merr == nil, merr
		})
		if err != nil {
			return err
		}
		return settlement{h.bills, h.openings}.settle(ctx, cmd.TenantID, supplierID, cmd.Allocations, now)
	})
	return ApplyAdvanceResult{}, err
}
