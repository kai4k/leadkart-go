package command

import (
	"context"
	"fmt"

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

// OpenInvoiceReceivableCommand opens the receivable of an invoice just issued (orders.invoice_issued.v1). Who issued it
// and when are read from the invoice itself, the one record of them (the token's application is authored by the
// issuer, F9).
type OpenInvoiceReceivableCommand struct {
	TenantID       tenant.ID
	InvoiceID      invoice.ID
	OrderID        order.ID
	CustomerLeadID string
}

// OpenInvoiceReceivableHandler is the money step of an invoice's issue (owner 2026-12-15: one aggregate per
// transaction). The issue holds only its order's lock; this step takes the customer's money lock (P), recomputes the
// invoice's receivable (an upsert from the source rows, so a redelivery writes the same row), then applies the order's
// held token to it (the token saga, [applyHeldEarmarks]), in its own transaction.
//
// The receivable row is no guard of a first delivery: any money write on the order between the issue and this step
// (a cleared cheque, a credit note) may open it first, by the same upsert. The token's guard is the receipt's own
// earmark, moved held → applied under its row lock: a redelivery, or a step that runs after the token was applied by a
// late acceptance, finds nothing held and applies nothing.
type OpenInvoiceReceivableHandler struct {
	uow         pg.UnitOfWork
	money       MoneyLocker
	receivables ReceivableRefresher
	tokens      TokenMoney
}

// NewOpenInvoiceReceivableHandler wires the handler. Every dependency is required.
func NewOpenInvoiceReceivableHandler(uow pg.UnitOfWork, money MoneyLocker, receivables ReceivableRefresher, tokens TokenMoney) OpenInvoiceReceivableHandler {
	if uow == nil || money == nil || receivables == nil {
		panic("command: NewOpenInvoiceReceivableHandler needs the unit of work, the money lock and the receivables")
	}
	tokens.check("NewOpenInvoiceReceivableHandler")
	return OpenInvoiceReceivableHandler{uow: uow, money: money, receivables: receivables, tokens: tokens}
}

// Handle opens (or recomputes) the invoice's receivable under the customer's money lock and applies the order's held
// token to it. An event that names no company, invoice, order or customer is [invoice.ErrInvalid]; an invoice that is
// not there (or is another order's) too, read before the lock (an invoice never changes).
func (h OpenInvoiceReceivableHandler) Handle(ctx context.Context, cmd OpenInvoiceReceivableCommand) error {
	if cmd.TenantID == "" || cmd.InvoiceID == "" || cmd.OrderID == "" || cmd.CustomerLeadID == "" {
		return fmt.Errorf("orders open_invoice_receivable: %w: the company, the invoice, the order and the customer are required", invoice.ErrInvalid)
	}
	err := h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		inv, err := h.tokens.Invoices.GetByID(ctx, cmd.TenantID, cmd.InvoiceID)
		if err != nil {
			return fmt.Errorf("read the invoice: %w", err)
		}
		if inv.OrderID() != cmd.OrderID {
			return fmt.Errorf("%w: the invoice is another order's", invoice.ErrInvalid)
		}
		if err := h.money.LockMoney(ctx, cmd.TenantID, cmd.CustomerLeadID); err != nil {
			return fmt.Errorf("lock the customer's money: %w", err)
		}
		return h.refreshAndApply(ctx, cmd.TenantID, inv)
	})
	if err != nil {
		return fmt.Errorf("orders open_invoice_receivable: %w", err)
	}
	return nil
}

// refreshAndApply is the step itself, under the customer's money lock the caller holds: the invoice's receivable recomputed
// from its source rows (an upsert), then the order's held token applied to it. A "Try again" of a held token runs it too.
func (h OpenInvoiceReceivableHandler) refreshAndApply(ctx context.Context, tid tenant.ID, inv *invoice.Invoice) error {
	if err := h.receivables.RefreshReceivable(ctx, tid, inv.OrderID()); err != nil {
		return err
	}
	return h.tokens.applyToInvoice(ctx, tid, inv)
}
