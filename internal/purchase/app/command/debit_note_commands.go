package command

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/docnumber"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

// IssueDebitNoteCommand is the input of POST /purchase/debit-notes.
type IssueDebitNoteCommand struct {
	TenantID   tenant.ID
	Actor      membership.ID
	SupplierID string
	// BillID is the bill whose outstanding amount the note lowers; empty for none.
	BillID string
	Reason debitnote.Reason
	Lines  []debitnote.LineInput
}

// IssueDebitNoteResult carries the note's id and its number.
type IssueDebitNoteResult struct {
	NoteID debitnote.ID
	Number string
}

// IssueDebitNoteHandler issues a debit note: ONE tenant transaction. The note's value comes off the
// bill's outstanding amount under the bill's lock; the goods of an expired or damaged return leave
// quarantine through Inventory's return_to_maker step, batches in id order.
type IssueDebitNoteHandler struct {
	uow       pg.TenantUnitOfWork
	notes     debitnote.Repository
	bills     bill.Repository
	suppliers supplier.Repository
	stock     StockReturner
	numbers   docnumber.Allocator
	now       func() time.Time
	newID     func() debitnote.ID
}

// NewIssueDebitNoteHandler wires the handler; newID is required, now nil → time.Now.
func NewIssueDebitNoteHandler(uow pg.TenantUnitOfWork, notes debitnote.Repository, bills bill.Repository, suppliers supplier.Repository, stock StockReturner, numbers docnumber.Allocator, now func() time.Time, newID func() debitnote.ID) IssueDebitNoteHandler {
	if newID == nil {
		panic("command: NewIssueDebitNoteHandler newID required")
	}
	if now == nil {
		now = time.Now
	}
	return IssueDebitNoteHandler{uow: uow, notes: notes, bills: bills, suppliers: suppliers, stock: stock, numbers: numbers, now: now, newID: newID}
}

// Handle issues the note. Refusals: supplier.ErrNotFound, debitnote.ErrInvalid, bill.ErrNotFound,
// ErrBillNotOfSupplier, bill.ErrExceedsOutstanding, ErrBatchNotFound, ErrNotQuarantined.
func (h IssueDebitNoteHandler) Handle(ctx context.Context, cmd IssueDebitNoteCommand) (IssueDebitNoteResult, error) {
	if err := requireTenant("issue debit note", cmd.TenantID); err != nil {
		return IssueDebitNoteResult{}, err
	}
	var out IssueDebitNoteResult
	err := h.uow.WithinTenantTx(ctx, cmd.TenantID.String(), func(ctx context.Context) error {
		if _, err := h.suppliers.GetByID(ctx, cmd.TenantID, supplier.ID(cmd.SupplierID)); err != nil {
			return err
		}
		seq, err := h.numbers.Allocate(ctx, cmd.TenantID, cmd.Actor, docnumber.KindDebitNote)
		if err != nil {
			return fmt.Errorf("issue debit note: %w", err)
		}
		number := docnumber.Format(docnumber.KindDebitNote, seq)
		d, err := debitnote.New(debitnote.NewInput{ID: h.newID(), TenantID: cmd.TenantID, NumberSeq: seq, Actor: cmd.Actor,
			SupplierID: cmd.SupplierID, BillID: cmd.BillID, Reason: cmd.Reason, Lines: cmd.Lines, Now: h.now()})
		if err != nil {
			return err
		}
		if cmd.BillID != "" {
			if err := h.lowerBill(ctx, cmd, d.Amount()); err != nil {
				return err
			}
		}
		if err := h.returnGoods(ctx, cmd, d, number); err != nil {
			return err
		}
		if err := h.notes.Add(ctx, d); err != nil {
			return err
		}
		out = IssueDebitNoteResult{NoteID: d.ID(), Number: number}
		return nil
	})
	return out, err
}

func (h IssueDebitNoteHandler) lowerBill(ctx context.Context, cmd IssueDebitNoteCommand, amount int64) error {
	now := h.now()
	return h.bills.UpdateByID(ctx, cmd.TenantID, bill.ID(cmd.BillID), func(b *bill.Bill) (bool, error) {
		if b.SupplierID() != cmd.SupplierID {
			return false, ErrBillNotOfSupplier
		}
		merr := b.ApplyDebit(amount, now)
		return merr == nil, merr
	})
}

// returnGoods sends the quarantined units of an expired or damaged note back to the maker, per batch,
// batches in id order (a batch on two lines goes back in one step).
func (h IssueDebitNoteHandler) returnGoods(ctx context.Context, cmd IssueDebitNoteCommand, d *debitnote.DebitNote, number string) error {
	if !d.Reason().ReturnsGoods() {
		return nil
	}
	perBatch := map[string]int64{}
	for _, l := range d.Lines() {
		perBatch[l.BatchID] += l.Qty
	}
	batchIDs := make([]string, 0, len(perBatch))
	for id := range perBatch {
		batchIDs = append(batchIDs, id)
	}
	slices.Sort(batchIDs)
	for _, id := range batchIDs {
		if err := h.stock.ReturnStock(ctx, ReturnStockRequest{TenantID: cmd.TenantID, Actor: cmd.Actor, BatchID: id, Quantity: perBatch[id], Reference: number}); err != nil {
			return err
		}
	}
	return nil
}

// ----- record the supplier's credit note ---------------------------------------

// RecordCreditNoteCommand is the input of POST /debit-notes/{id}/credit-note.
type RecordCreditNoteCommand struct {
	TenantID  tenant.ID
	NoteID    debitnote.ID
	CreditRef string
}

// RecordCreditNoteResult is empty: the answer is the resource, read by the caller (ADR 0074).
type RecordCreditNoteResult struct{}

// RecordCreditNoteHandler records the supplier's GST credit-note number on a debit note.
type RecordCreditNoteHandler struct {
	notes debitnote.Repository
	now   func() time.Time
}

// NewRecordCreditNoteHandler wires the handler; now nil → time.Now.
func NewRecordCreditNoteHandler(notes debitnote.Repository, now func() time.Time) RecordCreditNoteHandler {
	if now == nil {
		now = time.Now
	}
	return RecordCreditNoteHandler{notes: notes, now: now}
}

// Handle records the reference under the note's row lock.
func (h RecordCreditNoteHandler) Handle(ctx context.Context, cmd RecordCreditNoteCommand) (RecordCreditNoteResult, error) {
	if err := requireTenant("record credit note", cmd.TenantID); err != nil {
		return RecordCreditNoteResult{}, err
	}
	now := h.now()
	err := h.notes.UpdateByID(ctx, cmd.TenantID, cmd.NoteID, func(d *debitnote.DebitNote) (bool, error) {
		merr := d.RecordCreditNote(cmd.CreditRef, now)
		return merr == nil, merr
	})
	return RecordCreditNoteResult{}, err
}
