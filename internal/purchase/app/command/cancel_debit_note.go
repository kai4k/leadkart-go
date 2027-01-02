package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/debitnote"
)

// CancelDebitNoteCommand cancels an issued debit note entered wrongly.
type CancelDebitNoteCommand struct {
	TenantID tenancy.ID
	Actor    memberid.ID
	NoteID   debitnote.ID
	Reason   string
}

// CancelDebitNoteHandler cancels a note and gives its bill back what the note took off it, under the
// supplier's money lock.
type CancelDebitNoteHandler struct {
	uow   pg.TenantUnitOfWork
	money MoneyLocker
	notes debitnote.Repository
	bills bill.Repository
	now   func() time.Time
}

// NewCancelDebitNoteHandler wires the handler. Every argument is required.
func NewCancelDebitNoteHandler(uow pg.TenantUnitOfWork, money MoneyLocker, notes debitnote.Repository, bills bill.Repository, now func() time.Time) CancelDebitNoteHandler {
	if uow == nil || money == nil || notes == nil || bills == nil || now == nil {
		panic("command: NewCancelDebitNoteHandler requires every dependency")
	}
	return CancelDebitNoteHandler{uow: uow, money: money, notes: notes, bills: bills, now: now}
}

// Handle cancels the note. Refusals: debitnote.ErrNotFound, ErrNotIssued, ErrCancelled, ErrCreditApplied, ErrInvalid.
func (h CancelDebitNoteHandler) Handle(ctx context.Context, cmd CancelDebitNoteCommand) error {
	if err := requireTenant("cancel debit note", cmd.TenantID); err != nil {
		return err
	}
	return h.uow.WithinTenantTx(ctx, cmd.TenantID, func(ctx context.Context) error {
		now := h.now().UTC()
		if err := lockMoneyOfNote(ctx, h.money, h.notes, cmd.TenantID, cmd.NoteID); err != nil {
			return fmt.Errorf("cancel debit note: %w", err)
		}
		return h.notes.UpdateByID(ctx, cmd.TenantID, cmd.NoteID, func(d *debitnote.DebitNote) (bool, error) {
			if err := d.Cancel(cmd.Reason, cmd.Actor, now); err != nil {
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
	})
}
