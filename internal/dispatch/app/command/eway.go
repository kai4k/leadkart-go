package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
)

// EwayRuleReader is Dispatch's port to the company's commerce policy (a query bridge): whether a dispatch over the
// threshold without an e-way bill is refused (block) or only warned about.
type EwayRuleReader interface {
	EwayBlocks(ctx context.Context, tenantID tenancy.ID) (bool, error)
}

// RecordEwayBillCommand records or replaces a note's e-way bill.
type RecordEwayBillCommand struct {
	TenantID          tenancy.ID
	ConsignmentNoteID consignmentnote.ID
	Bill              consignmentnote.EwayBill
	By                memberid.ID
}

// RecordEwayBillHandler records the bill in the note's own transaction.
type RecordEwayBillHandler struct {
	notes consignmentnote.Repository
	now   func() time.Time
}

// NewRecordEwayBillHandler wires the handler.
func NewRecordEwayBillHandler(notes consignmentnote.Repository, now func() time.Time) RecordEwayBillHandler {
	if notes == nil || now == nil {
		panic("command: NewRecordEwayBillHandler notes and now required")
	}
	return RecordEwayBillHandler{notes: notes, now: now}
}

// Handle records the bill.
func (h RecordEwayBillHandler) Handle(ctx context.Context, cmd RecordEwayBillCommand) error {
	err := h.notes.UpdateByID(ctx, cmd.TenantID, cmd.ConsignmentNoteID, func(cn *consignmentnote.ConsignmentNote) (bool, error) {
		return true, cn.RecordEwayBill(cmd.Bill, cmd.By, h.now())
	})
	if err != nil {
		return fmt.Errorf("record e-way bill: %w", err)
	}
	return nil
}

// RecordInvoiceValueCommand is the order's issued invoice as Dispatch keeps it.
type RecordInvoiceValueCommand struct {
	TenantID       tenancy.ID
	OrderID        consignmentnote.OrderID
	InvoiceNumber  string
	EwayValuePaise int64
}

// RecordInvoiceValueHandler records the invoice and copies it onto the order's note, under the order's note lock: a
// note created later copies it from the record.
type RecordInvoiceValueHandler struct {
	uow      pg.UnitOfWork
	lock     consignmentnote.OrderNotesLocker
	invoices consignmentnote.InvoiceRepository
}

// NewRecordInvoiceValueHandler wires the handler.
func NewRecordInvoiceValueHandler(uow pg.UnitOfWork, lock consignmentnote.OrderNotesLocker, invoices consignmentnote.InvoiceRepository) RecordInvoiceValueHandler {
	if uow == nil || lock == nil || invoices == nil {
		panic("command: NewRecordInvoiceValueHandler uow, lock and invoices required")
	}
	return RecordInvoiceValueHandler{uow: uow, lock: lock, invoices: invoices}
}

// Handle records the value.
func (h RecordInvoiceValueHandler) Handle(ctx context.Context, cmd RecordInvoiceValueCommand) error {
	err := h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		if err := h.lock.LockOrderNotes(ctx, cmd.TenantID, cmd.OrderID); err != nil {
			return fmt.Errorf("lock the order's notes: %w", err)
		}
		return h.invoices.Add(ctx, cmd.TenantID, cmd.OrderID, cmd.InvoiceNumber, cmd.EwayValuePaise)
	})
	if err != nil {
		return fmt.Errorf("dispatch record_invoice_value: %w", err)
	}
	return nil
}
