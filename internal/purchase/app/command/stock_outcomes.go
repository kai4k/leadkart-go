package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/goodsreceipt"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/material"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/purchaseorder"
)

// Inventory's answers to the two requests Purchase sends it (design X4E §3, §4), and the resend of a request that
// stalled. Each answer settles a Pending document in ONE tenant transaction, guarded by the document's own state
// (Idempotent by state: machine at the subscribers): a document that is no longer pending is left as it is,
// so a redelivered or late answer changes nothing.

// ----- goods receipt: received ---------------------------------------------------

// ConfirmReceiptCommand is Inventory's yes: every product line of the receipt came in, Batches names the batch of each.
type ConfirmReceiptCommand struct {
	TenantID  tenancy.ID
	ReceiptID goodsreceipt.ID
	Batches   []goodsreceipt.BatchOfLine
}

// ConfirmReceiptHandler settles a Pending receipt as received: the batches are attached to its lines and its packing
// material lines move into the material ledger (a material accepted while active completes even if it was
// deactivated since, so this step cannot refuse). The receipt becomes billable.
type ConfirmReceiptHandler struct {
	uow       pg.TenantUnitOfWork
	lock      MaterialLocker
	receipts  goodsreceipt.Repository
	materials material.Repository
	now       func() time.Time
	newMoveID func() string
}

// NewConfirmReceiptHandler wires the handler; every dependency is required.
func NewConfirmReceiptHandler(uow pg.TenantUnitOfWork, lock MaterialLocker, receipts goodsreceipt.Repository, materials material.Repository, now func() time.Time, newMoveID func() string) ConfirmReceiptHandler {
	if uow == nil || lock == nil || receipts == nil || materials == nil || now == nil || newMoveID == nil {
		panic("command: NewConfirmReceiptHandler requires every dependency")
	}
	return ConfirmReceiptHandler{uow: uow, lock: lock, receipts: receipts, materials: materials, now: now, newMoveID: newMoveID}
}

// Handle confirms the receipt. A receipt that is no longer pending is left as it is (a repeated answer).
func (h ConfirmReceiptHandler) Handle(ctx context.Context, cmd ConfirmReceiptCommand) error {
	return h.uow.WithinTenantTx(ctx, tenancy.ID(cmd.TenantID), func(ctx context.Context) error {
		now := h.now().UTC()
		if err := h.lockMaterialsOf(ctx, cmd); err != nil {
			return fmt.Errorf("purchase confirm receipt: %w", err)
		}
		err := h.receipts.UpdateByID(ctx, cmd.TenantID, cmd.ReceiptID, func(g *goodsreceipt.GoodsReceipt) (bool, error) {
			if g.Status() != goodsreceipt.StatusPending {
				return false, nil
			}
			if err := g.Confirm(cmd.Batches, now); err != nil {
				return false, err
			}
			return true, moveMaterials(ctx, h.materials, g, g.CreatedBy(), h.newMoveID, now, false)
		})
		if err != nil {
			return fmt.Errorf("purchase confirm receipt: %w", err)
		}
		return nil
	})
}

// lockMaterialsOf takes the company's packing-material lock before the receipt's when the receipt has material lines
// to move ([MaterialLocker]); its lines never change, so they are read unlocked.
// The unlocked read only chooses whether to take the lock: the UpdateByID closure reads the receipt again FOR
// UPDATE and is the authority on what happens to it.
func (h ConfirmReceiptHandler) lockMaterialsOf(ctx context.Context, cmd ConfirmReceiptCommand) error {
	g, err := h.receipts.GetByID(ctx, cmd.TenantID, cmd.ReceiptID)
	if err != nil {
		return err
	}
	if len(g.MaterialLines()) == 0 {
		return nil
	}
	return h.lock.LockMaterials(ctx, cmd.TenantID)
}

// ----- goods receipt: failed -------------------------------------------------------

// FailReceiptCommand is Inventory's no: nothing of the receipt came in, for the reason Failure names.
type FailReceiptCommand struct {
	TenantID  tenancy.ID
	ReceiptID goodsreceipt.ID
	Failure   goodsreceipt.Failure
}

// FailReceiptHandler settles a Pending receipt as failed, with its number and the reason, and takes the receipt's
// quantities off its purchase order again (the compensation of the over-receipt lock, which never refuses).
type FailReceiptHandler struct {
	uow      pg.TenantUnitOfWork
	receipts goodsreceipt.Repository
	orders   purchaseorder.Repository
	now      func() time.Time
}

// NewFailReceiptHandler wires the handler; every dependency is required.
func NewFailReceiptHandler(uow pg.TenantUnitOfWork, receipts goodsreceipt.Repository, orders purchaseorder.Repository, now func() time.Time) FailReceiptHandler {
	if uow == nil || receipts == nil || orders == nil || now == nil {
		panic("command: NewFailReceiptHandler requires every dependency")
	}
	return FailReceiptHandler{uow: uow, receipts: receipts, orders: orders, now: now}
}

// Handle fails the receipt. A receipt that is no longer pending is left as it is (a repeated answer).
func (h FailReceiptHandler) Handle(ctx context.Context, cmd FailReceiptCommand) error {
	return h.uow.WithinTenantTx(ctx, tenancy.ID(cmd.TenantID), func(ctx context.Context) error {
		now := h.now().UTC()
		err := h.receipts.UpdateByID(ctx, cmd.TenantID, cmd.ReceiptID, func(g *goodsreceipt.GoodsReceipt) (bool, error) {
			if g.Status() != goodsreceipt.StatusPending {
				return false, nil
			}
			if err := g.Fail(cmd.Failure, now); err != nil {
				return false, err
			}
			return true, reverseOrderReceipt(ctx, h.orders, g, now)
		})
		if err != nil {
			return fmt.Errorf("purchase fail receipt: %w", err)
		}
		return nil
	})
}

// reverseOrderReceipt takes a failed or cancelled receipt's quantities off the order it was posted against.
func reverseOrderReceipt(ctx context.Context, orders purchaseorder.Repository, g *goodsreceipt.GoodsReceipt, now time.Time) error {
	if g.PurchaseOrderID() == "" {
		return nil
	}
	var rs []purchaseorder.LineReceipt
	for _, l := range g.Lines() {
		rs = append(rs, purchaseorder.LineReceipt{LineNo: l.POLineNo, Qty: l.ReceivedQty, Free: l.FreeQty})
	}
	return orders.UpdateByID(ctx, g.TenantID(), purchaseorder.ID(g.PurchaseOrderID()), func(po *purchaseorder.PurchaseOrder) (bool, error) {
		return true, po.ReverseReceipt(g.ID().String(), rs, now)
	})
}

// ----- debit note: issued ----------------------------------------------------------

// IssueDebitNoteOnReturnCommand is Inventory's yes: the note's units went back to the maker.
type IssueDebitNoteOnReturnCommand struct {
	TenantID tenancy.ID
	NoteID   debitnote.ID
}

// IssueDebitNoteOnReturnHandler settles a Pending debit note as issued: its goods are back with the maker. (The note
// already lowered its bill's outstanding when it was recorded: that is the lock this confirms.) A note that names no
// bill holds its amount as credit from then on, the supplier's money, so the handler takes the supplier's money lock
// before the note ([creditSettlement]).
type IssueDebitNoteOnReturnHandler struct {
	uow   pg.TenantUnitOfWork
	money MoneyLocker
	notes debitnote.Repository
	now   func() time.Time
}

// NewIssueDebitNoteOnReturnHandler wires the handler; every dependency is required.
func NewIssueDebitNoteOnReturnHandler(uow pg.TenantUnitOfWork, money MoneyLocker, notes debitnote.Repository, now func() time.Time) IssueDebitNoteOnReturnHandler {
	if uow == nil || money == nil || notes == nil || now == nil {
		panic("command: NewIssueDebitNoteOnReturnHandler requires every dependency")
	}
	return IssueDebitNoteOnReturnHandler{uow: uow, money: money, notes: notes, now: now}
}

// Handle issues the note. A note that is no longer pending is left as it is (a repeated answer).
func (h IssueDebitNoteOnReturnHandler) Handle(ctx context.Context, cmd IssueDebitNoteOnReturnCommand) error {
	err := h.uow.WithinTenantTx(ctx, tenancy.ID(cmd.TenantID), func(ctx context.Context) error {
		if err := lockMoneyOfNote(ctx, h.money, h.notes, cmd.TenantID, cmd.NoteID); err != nil {
			return err
		}
		return h.notes.UpdateByID(ctx, cmd.TenantID, cmd.NoteID, func(d *debitnote.DebitNote) (bool, error) {
			if d.Status() != debitnote.StatusPending {
				return false, nil
			}
			return true, d.Issue(h.now().UTC())
		})
	})
	if err != nil {
		return fmt.Errorf("purchase issue debit note: %w", err)
	}
	return nil
}

// lockMoneyOfNote takes the money lock of the note's supplier, read unlocked first (a note's supplier never changes):
// the first lock of a write that moves the note's money or its bill's ([creditSettlement]).
func lockMoneyOfNote(ctx context.Context, money MoneyLocker, notes debitnote.Repository, tid tenancy.ID, id debitnote.ID) error {
	seen, err := notes.GetByID(ctx, tid, id)
	if err != nil {
		return err
	}
	return money.LockMoney(ctx, tid, seen.SupplierID())
}

// ----- debit note: failed ----------------------------------------------------------

// FailDebitNoteCommand is Inventory's no: nothing was sent back, for the reason Failure names.
type FailDebitNoteCommand struct {
	TenantID tenancy.ID
	NoteID   debitnote.ID
	Failure  debitnote.Failure
}

// FailDebitNoteHandler settles a Pending debit note as failed, with its number and the reason, and puts the note's
// amount back on the bill's outstanding (the compensation of the debit lock, which never refuses for an amount it
// debited). The bill's outstanding is the supplier's money, so the handler takes the supplier's money lock first,
// then the note, then the bill ([creditSettlement]).
type FailDebitNoteHandler struct {
	uow   pg.TenantUnitOfWork
	money MoneyLocker
	notes debitnote.Repository
	bills bill.Repository
	now   func() time.Time
}

// NewFailDebitNoteHandler wires the handler; every dependency is required.
func NewFailDebitNoteHandler(uow pg.TenantUnitOfWork, money MoneyLocker, notes debitnote.Repository, bills bill.Repository, now func() time.Time) FailDebitNoteHandler {
	if uow == nil || money == nil || notes == nil || bills == nil || now == nil {
		panic("command: NewFailDebitNoteHandler requires every dependency")
	}
	return FailDebitNoteHandler{uow: uow, money: money, notes: notes, bills: bills, now: now}
}

// Handle fails the note. A note that is no longer pending is left as it is (a repeated answer).
func (h FailDebitNoteHandler) Handle(ctx context.Context, cmd FailDebitNoteCommand) error {
	return h.uow.WithinTenantTx(ctx, tenancy.ID(cmd.TenantID), func(ctx context.Context) error {
		now := h.now().UTC()
		if err := lockMoneyOfNote(ctx, h.money, h.notes, cmd.TenantID, cmd.NoteID); err != nil {
			return fmt.Errorf("purchase fail debit note: %w", err)
		}
		err := h.notes.UpdateByID(ctx, cmd.TenantID, cmd.NoteID, func(d *debitnote.DebitNote) (bool, error) {
			if d.Status() != debitnote.StatusPending {
				return false, nil
			}
			if err := d.Fail(cmd.Failure, now); err != nil {
				return false, err
			}
			lowered := d.Amount() - d.OverBillPaise() // the rest was never taken off the bill
			if d.BillID() == "" || lowered == 0 {
				return true, nil
			}
			return true, h.bills.UpdateByID(ctx, cmd.TenantID, bill.ID(d.BillID()), func(b *bill.Bill) (bool, error) {
				return true, b.ReverseDebit(d.ID().String(), lowered, now)
			})
		})
		if err != nil {
			return fmt.Errorf("purchase fail debit note: %w", err)
		}
		return nil
	})
}

// ----- resend ----------------------------------------------------------------------

// ResendStockRequestCommand names the document whose request to Inventory is sent again: exactly one of Receipt and
// Note.
type ResendStockRequestCommand struct {
	TenantID tenancy.ID
	Receipt  goodsreceipt.ID
	Note     debitnote.ID
}

// ResendStockRequestHandler sends a Pending document's request to Inventory again, as it was and under the same id
// ("Try again" of a stalled receipt or note, design X4E §6): Inventory answers a request it already decided from its
// ledger, so the stock moves once. A document that is not pending is [goodsreceipt.ErrNotPending] or
// [debitnote.ErrNotPending].
type ResendStockRequestHandler struct {
	receipts goodsreceipt.Repository
	notes    debitnote.Repository
	now      func() time.Time
}

// NewResendStockRequestHandler wires the handler; every dependency is required.
func NewResendStockRequestHandler(receipts goodsreceipt.Repository, notes debitnote.Repository, now func() time.Time) ResendStockRequestHandler {
	if receipts == nil || notes == nil || now == nil {
		panic("command: NewResendStockRequestHandler requires every dependency")
	}
	return ResendStockRequestHandler{receipts: receipts, notes: notes, now: now}
}

// Handle re-sends the request of the receipt or the note the command names.
func (h ResendStockRequestHandler) Handle(ctx context.Context, cmd ResendStockRequestCommand) error {
	if err := requireTenant("resend stock request", cmd.TenantID); err != nil {
		return err
	}
	switch {
	case cmd.Receipt != "" && cmd.Note == "":
		return h.receipts.UpdateByID(ctx, cmd.TenantID, cmd.Receipt, func(g *goodsreceipt.GoodsReceipt) (bool, error) {
			err := g.Resend(h.now().UTC())
			return err == nil, err
		})
	case cmd.Note != "" && cmd.Receipt == "":
		return h.notes.UpdateByID(ctx, cmd.TenantID, cmd.Note, func(d *debitnote.DebitNote) (bool, error) {
			err := d.Resend(h.now().UTC())
			return err == nil, err
		})
	}
	return errors.New("resend stock request: name a receipt or a debit note")
}

// ----- abandon ---------------------------------------------------------------------

// AbandonStockRequestCommand names the document whose member stopped waiting for Inventory: exactly one of Receipt
// and Note.
type AbandonStockRequestCommand struct {
	TenantID tenancy.ID
	Receipt  goodsreceipt.ID
	Note     debitnote.ID
	Actor    memberid.ID
}

// AbandonStockRequestHandler asks Inventory to settle a request that has no answer. Inventory refuses it if it never
// decided it and repeats its answer if it did, so the document moves only on Inventory's word and stock is never
// counted both ways. A document that is not waiting is [goodsreceipt.ErrNotPending] or [debitnote.ErrNotPending].
type AbandonStockRequestHandler struct {
	receipts goodsreceipt.Repository
	notes    debitnote.Repository
	now      func() time.Time
}

// NewAbandonStockRequestHandler wires the handler; every dependency is required.
func NewAbandonStockRequestHandler(receipts goodsreceipt.Repository, notes debitnote.Repository, now func() time.Time) AbandonStockRequestHandler {
	if receipts == nil || notes == nil || now == nil {
		panic("command: NewAbandonStockRequestHandler requires every dependency")
	}
	return AbandonStockRequestHandler{receipts: receipts, notes: notes, now: now}
}

// Handle abandons the request of the receipt or the note the command names.
func (h AbandonStockRequestHandler) Handle(ctx context.Context, cmd AbandonStockRequestCommand) error {
	if err := requireTenant("abandon stock request", cmd.TenantID); err != nil {
		return err
	}
	switch {
	case cmd.Receipt != "" && cmd.Note == "":
		return h.receipts.UpdateByID(ctx, cmd.TenantID, cmd.Receipt, func(g *goodsreceipt.GoodsReceipt) (bool, error) {
			err := g.Abandon(cmd.Actor, h.now().UTC())
			return err == nil, err
		})
	case cmd.Note != "" && cmd.Receipt == "":
		return h.notes.UpdateByID(ctx, cmd.TenantID, cmd.Note, func(d *debitnote.DebitNote) (bool, error) {
			err := d.Abandon(cmd.Actor, h.now().UTC())
			return err == nil, err
		})
	}
	return errors.New("abandon stock request: name a receipt or a debit note")
}
