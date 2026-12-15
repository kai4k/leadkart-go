package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// ReceivableRefresher is the money side of an issued invoice: its receivable row, what the customer owes on it.
type ReceivableRefresher interface {
	// RefreshReceivable recomputes the order's invoice receivable from the source rows (an upsert) in the transaction
	// on ctx, under the customer's money lock the caller holds; a no-op while the order has no invoice.
	RefreshReceivable(ctx context.Context, tid tenant.ID, orderID order.ID) error
}

// OpenInvoiceReceivableCommand opens the receivable of an invoice just issued (orders.invoice_issued.v1). Author is the
// invoice's issuer pair (the token application of plan 2 Task 7 is authored by it).
type OpenInvoiceReceivableCommand struct {
	TenantID       tenant.ID
	InvoiceID      invoice.ID
	OrderID        order.ID
	CustomerLeadID string
	IssuedAt       time.Time
	Author         invoice.Issuer
}

// OpenInvoiceReceivableHandler is the money step of an invoice's issue (owner 2026-12-15: one aggregate per
// transaction). The issue holds only its order's lock; this step takes the customer's money lock (P), then recomputes the
// invoice's receivable, in its own transaction. It is idempotent: the recompute is an upsert from the source rows, so a
// redelivery writes the same row.
type OpenInvoiceReceivableHandler struct {
	uow         pg.UnitOfWork
	money       MoneyLocker
	receivables ReceivableRefresher
}

// NewOpenInvoiceReceivableHandler wires the handler. Every dependency is required.
func NewOpenInvoiceReceivableHandler(uow pg.UnitOfWork, money MoneyLocker, receivables ReceivableRefresher) OpenInvoiceReceivableHandler {
	if uow == nil || money == nil || receivables == nil {
		panic("command: NewOpenInvoiceReceivableHandler needs the unit of work, the money lock and the receivables")
	}
	return OpenInvoiceReceivableHandler{uow: uow, money: money, receivables: receivables}
}

// Handle opens (or recomputes) the invoice's receivable under the customer's money lock. An event that names no
// company, order or customer is [invoice.ErrInvalid].
func (h OpenInvoiceReceivableHandler) Handle(ctx context.Context, cmd OpenInvoiceReceivableCommand) error {
	if cmd.TenantID == "" || cmd.OrderID == "" || cmd.CustomerLeadID == "" {
		return fmt.Errorf("orders open_invoice_receivable: %w: the company, the order and the customer are required", invoice.ErrInvalid)
	}
	err := h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		if err := h.money.LockMoney(ctx, cmd.TenantID, cmd.CustomerLeadID); err != nil {
			return fmt.Errorf("lock the customer's money: %w", err)
		}
		return h.receivables.RefreshReceivable(ctx, cmd.TenantID, cmd.OrderID)
	})
	if err != nil {
		return fmt.Errorf("orders open_invoice_receivable: %w", err)
	}
	return nil
}
