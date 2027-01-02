package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
)

// MarkRestockedCommand names the credit note whose goods Inventory says it has received.
type MarkRestockedCommand struct {
	TenantID     tenancy.ID
	CreditNoteID creditnote.ID
}

// MarkRestockedHandler ends the wait of a note's returned goods.
type MarkRestockedHandler struct {
	restocks creditnote.RestockRepository
	now      func() time.Time
}

// NewMarkRestockedHandler wires the handler; every dependency is required.
func NewMarkRestockedHandler(restocks creditnote.RestockRepository, now func() time.Time) MarkRestockedHandler {
	if restocks == nil || now == nil {
		panic("command: NewMarkRestockedHandler requires every dependency")
	}
	return MarkRestockedHandler{restocks: restocks, now: now}
}

// Handle records the answer; a redelivered one changes nothing.
func (h MarkRestockedHandler) Handle(ctx context.Context, cmd MarkRestockedCommand) error {
	err := h.restocks.UpdateRestock(ctx, cmd.TenantID, cmd.CreditNoteID, func(r *creditnote.Restock) (bool, error) {
		return r.MarkRestocked(h.now()), nil
	})
	if err != nil {
		return fmt.Errorf("orders mark_restocked: %w", err)
	}
	return nil
}

// ResendRestockCommand names the credit note whose goods are asked of Inventory again.
type ResendRestockCommand struct {
	TenantID     tenancy.ID
	CreditNoteID creditnote.ID
}

// ResendRestockHandler is "Try again" of a return Inventory has not answered. Inventory receives a note's goods once and
// answers a repeat from what it recorded, so asking again never adds the stock twice.
type ResendRestockHandler struct {
	uow      pg.UnitOfWork
	restocks creditnote.RestockRepository
	notes    creditNoteFinder
	invoices invoiceFinder
	events   OutboxEnqueuer
	now      func() time.Time
}

type creditNoteFinder interface {
	GetByID(ctx context.Context, tenantID tenancy.ID, id creditnote.ID) (*creditnote.CreditNote, error)
}

type invoiceFinder interface {
	GetByID(ctx context.Context, tenantID tenancy.ID, id invoice.ID) (*invoice.Invoice, error)
}

// NewResendRestockHandler wires the handler; every dependency is required.
func NewResendRestockHandler(uow pg.UnitOfWork, restocks creditnote.RestockRepository, notes creditNoteFinder, invoices invoiceFinder, events OutboxEnqueuer, now func() time.Time) ResendRestockHandler {
	if uow == nil || restocks == nil || notes == nil || invoices == nil || events == nil || now == nil {
		panic("command: NewResendRestockHandler requires every dependency")
	}
	return ResendRestockHandler{uow: uow, restocks: restocks, notes: notes, invoices: invoices, events: events, now: now}
}

// Handle asks again. A note that is not there is [creditnote.ErrNotFound]; one that waits for no goods is
// [ErrNothingPending].
func (h ResendRestockHandler) Handle(ctx context.Context, cmd ResendRestockCommand) error {
	// the note and its invoice never change, so they are read before the transaction
	cn, err := h.notes.GetByID(ctx, cmd.TenantID, cmd.CreditNoteID)
	if err != nil {
		return fmt.Errorf("orders resend_restock: %w", err)
	}
	if cn.Restock() == nil {
		return fmt.Errorf("orders resend_restock: %w", ErrNothingPending)
	}
	var orderID string // a note against an opening bill has no order
	if cn.InvoiceID() != "" {
		inv, err := h.invoices.GetByID(ctx, cmd.TenantID, cn.InvoiceID())
		if err != nil {
			return fmt.Errorf("orders resend_restock: %w", err)
		}
		orderID = inv.OrderID().String()
	}
	err = h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		err := h.restocks.UpdateRestock(ctx, cmd.TenantID, cmd.CreditNoteID, func(r *creditnote.Restock) (bool, error) {
			err := r.Resend(h.now())
			if errors.Is(err, creditnote.ErrNoRestockPending) {
				return false, ErrNothingPending
			}
			return err == nil, err
		})
		if err != nil {
			return err
		}
		return enqueueSalesReturn(ctx, h.events, cn, orderID)
	})
	if err != nil {
		return fmt.Errorf("orders resend_restock: %w", err)
	}
	return nil
}
