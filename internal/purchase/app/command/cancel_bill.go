package command

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
)

// CancelBillCommand cancels a bill nothing has settled.
type CancelBillCommand struct {
	TenantID tenancy.ID
	Bill     bill.ID
	Reason   string
	Actor    memberid.ID
}

// CancelBillResult is empty: the answer is the resource, read by the caller (ADR 0074).
type CancelBillResult struct{}

// CancelBillHandler cancels a bill. The bill's outstanding is its supplier's money, so the write takes the
// supplier's money lock and changes the bill only; its receipts take their quantities back by event
// ([ReleaseReceiptBillingHandler]).
type CancelBillHandler struct {
	uow   pg.TenantUnitOfWork
	money MoneyLocker
	bills bill.Repository
	notes debitnote.Repository
	now   func() time.Time
}

// NewCancelBillHandler wires the handler; every dependency is required.
func NewCancelBillHandler(uow pg.TenantUnitOfWork, money MoneyLocker, bills bill.Repository, notes debitnote.Repository, now func() time.Time) CancelBillHandler {
	if uow == nil || money == nil || bills == nil || notes == nil || now == nil {
		panic("purchase: cancel bill needs a unit of work, the money lock, the bills, the debit notes and a clock")
	}
	return CancelBillHandler{uow: uow, money: money, bills: bills, notes: notes, now: now}
}

// Handle cancels the bill: bill.ErrHasSettlements or bill.ErrAlreadyCancelled when it cannot be.
func (h CancelBillHandler) Handle(ctx context.Context, cmd CancelBillCommand) (CancelBillResult, error) {
	if err := requireTenant("cancel bill", cmd.TenantID); err != nil {
		return CancelBillResult{}, err
	}
	// whose money lock to take, read before the transaction: a bill never changes supplier
	b, err := h.bills.GetByID(ctx, cmd.TenantID, cmd.Bill)
	if err != nil {
		return CancelBillResult{}, err
	}
	supplierID := b.SupplierID()
	err = h.uow.WithinTenantTx(ctx, tenancy.ID(cmd.TenantID), func(ctx context.Context) error {
		if err := h.money.LockMoney(ctx, cmd.TenantID, supplierID); err != nil {
			return err
		}
		// a note whose money became credit left nothing debited on the bill, yet was valued from it
		notes, err := h.notes.ListLiveOfSupplier(ctx, cmd.TenantID, supplierID)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(notes, func(n *debitnote.DebitNote) bool { return n.BillID() == cmd.Bill.String() && n.Amount() > 0 }) {
			return bill.ErrHasSettlements
		}
		return h.bills.UpdateByID(ctx, cmd.TenantID, cmd.Bill, func(b *bill.Bill) (bool, error) {
			if err := b.Cancel(cmd.Reason, cmd.Actor, h.now()); err != nil {
				return false, err
			}
			return true, nil
		})
	})
	if err != nil {
		return CancelBillResult{}, fmt.Errorf("cancel bill: %w", err)
	}
	return CancelBillResult{}, nil
}

// ReleaseReceiptBillingCommand gives one receipt back what a cancelled bill had billed of it.
type ReleaseReceiptBillingCommand struct {
	TenantID tenancy.ID
	Receipt  string
	BillID   string
	Lines    []goodsreceipt.BillQty
}

// ReleaseReceiptBillingHandler lowers one receipt's billed quantities, one receipt per transaction.
type ReleaseReceiptBillingHandler struct {
	receipts goodsreceipt.Repository
	now      func() time.Time
}

// NewReleaseReceiptBillingHandler wires the handler; every dependency is required.
func NewReleaseReceiptBillingHandler(receipts goodsreceipt.Repository, now func() time.Time) ReleaseReceiptBillingHandler {
	if receipts == nil || now == nil {
		panic("purchase: release receipt billing needs the receipts and a clock")
	}
	return ReleaseReceiptBillingHandler{receipts: receipts, now: now}
}

// Handle releases the bill from the receipt; a redelivery changes nothing.
func (h ReleaseReceiptBillingHandler) Handle(ctx context.Context, cmd ReleaseReceiptBillingCommand) error {
	if err := requireTenant("release receipt billing", cmd.TenantID); err != nil {
		return err
	}
	err := h.receipts.UpdateByID(ctx, cmd.TenantID, goodsreceipt.ID(cmd.Receipt), func(g *goodsreceipt.GoodsReceipt) (bool, error) {
		return g.UnapplyBilling(cmd.BillID, cmd.Lines, h.now())
	})
	if err != nil {
		return fmt.Errorf("release receipt billing: %w", err)
	}
	return nil
}
