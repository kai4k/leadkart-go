package command

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/docnumber"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/payment"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

// WarningCashOverLimit is returned (never an error) when cash paid to one supplier in a day goes above
// 10,000 rupees: Income Tax Act s.40A(3) disallows the expense, so the person is told, not stopped.
const WarningCashOverLimit = "cash_over_limit"

// RecordPaymentCommand is the input of POST /purchase/payments.
type RecordPaymentCommand struct {
	TenantID    tenant.ID
	Actor       membership.ID
	SupplierID  string
	AmountPaise int64
	Method      payment.Method
	Reference   string
	PaidOn      time.Time
	// Allocations set the payment against named bills and opening payables; what is left is an advance on
	// account.
	Allocations []payment.Allocation
}

// RecordPaymentResult carries the payment's id, its number and any warning.
type RecordPaymentResult struct {
	PaymentID payment.ID
	Number    string
	Warnings  []string
}

// RecordPaymentHandler records a supplier payment: ONE tenant transaction, each allocated bill and opening
// payable locked in the one settlement order ([settle]), each allocation checked against what it still owes
// under that lock (so two payments racing for one bill cannot both take it), then the payment row.
type RecordPaymentHandler struct {
	uow       pg.TenantUnitOfWork
	payments  payment.Repository
	bills     bill.Repository
	openings  openingpayable.Repository
	suppliers supplier.Repository
	cash      CashLedger
	numbers   docnumber.Allocator
	now       func() time.Time
	newID     func() payment.ID
}

// NewRecordPaymentHandler wires the handler; newID is required, now is required.
func NewRecordPaymentHandler(uow pg.TenantUnitOfWork, payments payment.Repository, bills bill.Repository, openings openingpayable.Repository, suppliers supplier.Repository, cash CashLedger, numbers docnumber.Allocator, now func() time.Time, newID func() payment.ID) RecordPaymentHandler {
	if newID == nil {
		panic("command: NewRecordPaymentHandler newID required")
	}
	if now == nil {
		panic("purchase: now is required")
	}
	return RecordPaymentHandler{uow: uow, payments: payments, bills: bills, openings: openings, suppliers: suppliers, cash: cash, numbers: numbers, now: now, newID: newID}
}

// Handle records the payment. Refusals: supplier.ErrNotFound, payment.ErrInvalid, bill.ErrNotFound,
// openingpayable.ErrNotFound, ErrBillNotOfSupplier, bill.ErrExceedsOutstanding,
// openingpayable.ErrExceedsOutstanding, bill.ErrNeedsReview. A supplier switched off can
// still be paid: what is owed stays owed.
func (h RecordPaymentHandler) Handle(ctx context.Context, cmd RecordPaymentCommand) (RecordPaymentResult, error) {
	if err := requireTenant("record payment", cmd.TenantID); err != nil {
		return RecordPaymentResult{}, err
	}
	var out RecordPaymentResult
	err := h.uow.WithinTenantTx(ctx, cmd.TenantID.String(), func(ctx context.Context) error {
		if _, err := h.suppliers.GetByID(ctx, cmd.TenantID, supplier.ID(cmd.SupplierID)); err != nil {
			return err
		}
		warnings, err := h.cashWarning(ctx, cmd)
		if err != nil {
			return err
		}
		seq, err := h.numbers.Allocate(ctx, cmd.TenantID, cmd.Actor, docnumber.KindPayment)
		if err != nil {
			return fmt.Errorf("record payment: %w", err)
		}
		p, err := payment.New(payment.NewInput{ID: h.newID(), TenantID: cmd.TenantID, NumberSeq: seq, Actor: cmd.Actor, SupplierID: cmd.SupplierID,
			AmountPaise: cmd.AmountPaise, Method: cmd.Method, Reference: cmd.Reference, PaidOn: cmd.PaidOn, Allocations: cmd.Allocations, Now: h.now()})
		if err != nil {
			return err
		}
		if err := h.settle(ctx, cmd); err != nil {
			return err
		}
		if err := h.payments.Add(ctx, p); err != nil {
			return err
		}
		out = RecordPaymentResult{PaymentID: p.ID(), Number: docnumber.Format(docnumber.KindPayment, seq), Warnings: warnings}
		return nil
	})
	return out, err
}

// settle takes each allocation off its bill or opening payable.
func (h RecordPaymentHandler) settle(ctx context.Context, cmd RecordPaymentCommand) error {
	return settlement{h.bills, h.openings}.settle(ctx, cmd.TenantID, cmd.SupplierID, cmd.Allocations, h.now())
}

// settlement settles a payment's allocations: the purchase bills and the opening payables they name.
type settlement struct {
	bills    bill.Repository
	openings openingpayable.Repository
}

// settle takes each allocation off its bill or opening payable under that row's lock: the bills in id
// order, then the opening payables in id order (the one lock order of every payment write). A bill or an
// opening of another supplier is ErrBillNotOfSupplier; a held bill is bill.ErrNeedsReview; more than it
// owes is bill.ErrExceedsOutstanding or openingpayable.ErrExceedsOutstanding (an advance the company paid
// owes nothing).
func (s settlement) settle(ctx context.Context, tenantID tenant.ID, supplierID string, in []payment.Allocation, now time.Time) error {
	allocs := slices.Clone(in)
	slices.SortFunc(allocs, func(a, b payment.Allocation) int {
		return cmp.Or(cmp.Compare(lockRank(a), lockRank(b)), compareStrings(a.BillID+a.OpeningPayableID, b.BillID+b.OpeningPayableID))
	})
	for _, a := range allocs {
		var err error
		if a.IsOpening() {
			err = s.openings.UpdateByID(ctx, tenantID, openingpayable.ID(a.OpeningPayableID), func(o *openingpayable.OpeningPayable) (bool, error) {
				if o.SupplierID() != supplierID {
					return false, fmt.Errorf("%w: opening payable %s", ErrBillNotOfSupplier, a.OpeningPayableID)
				}
				merr := o.ApplyPayment(a.AmountPaise, now)
				return merr == nil, merr
			})
		} else {
			err = s.bills.UpdateByID(ctx, tenantID, bill.ID(a.BillID), func(b *bill.Bill) (bool, error) {
				if b.SupplierID() != supplierID {
					return false, ErrBillNotOfSupplier
				}
				merr := b.ApplyPayment(a.AmountPaise, now)
				return merr == nil, merr
			})
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// lockRank puts the bills before the opening payables in the lock order.
func lockRank(a payment.Allocation) int {
	if a.IsOpening() {
		return 1
	}
	return 0
}

// cashWarning names the s.40A(3) warning when this payment takes the day's cash to one supplier over the limit.
func (h RecordPaymentHandler) cashWarning(ctx context.Context, cmd RecordPaymentCommand) ([]string, error) {
	if cmd.Method != payment.MethodCash {
		return nil, nil
	}
	already, err := h.cash.CashPaidOn(ctx, cmd.TenantID, cmd.SupplierID, cmd.PaidOn)
	if err != nil {
		return nil, fmt.Errorf("record payment: cash paid today: %w", err)
	}
	if already+cmd.AmountPaise > payment.CashWarningPaise {
		return []string{WarningCashOverLimit}, nil
	}
	return nil, nil
}
