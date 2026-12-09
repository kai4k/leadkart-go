// Package command holds Orders CQRS command handlers.
//
// TDL Wild Workouts shape: each handler is a concrete struct with one Handle
// method, exposed as a field on the [app.Application] facade. Boundary
// discipline (ADR 0047): handlers depend only on domain repository interfaces
// + cross-cutting infra interfaces (pg.UnitOfWork, OutboxEnqueuer,
// invoicenumber.Allocator) — never pgx or a concrete adapter.
package command

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// StockExpiryChecker asks Inventory whether an order still holds units on a batch
// whose printed expiry month is over on the company's business day. Orders owns
// the question; the composition root binds it to an Inventory read, because
// modules never import each other.
type StockExpiryChecker interface {
	// HoldsExpiredStock is true when any batch the order holds is past its printed
	// expiry. An order with no hold at all answers false.
	HoldsExpiredStock(ctx context.Context, tenantID tenant.ID, orderID order.ID) (bool, error)
}

// HeldBatch names a batch an order holds units on: its id and its printed batch number.
type HeldBatch struct {
	ID     string
	Number string
}

// HeldStockMRPReader asks Inventory for a batch the order holds units on that carries no printed MRP:
// the invoice prints each batch's MRP and checks the sale rate against it (DPCO, Ruling 9). ok is
// false when every held batch has one (or nothing is held). Joins the transaction in ctx.
type HeldStockMRPReader interface {
	HeldBatchWithoutMRP(ctx context.Context, tenantID tenant.ID, orderID order.ID) (b HeldBatch, ok bool, err error)
}

// InvoiceTermsReader answers the two company rules an invoice's due date is made from: the
// default credit terms (days) and the business day's UTC offset (minutes). Orders reads them
// from its replica of the commerce policy; the pg adapter joins the transaction on ctx.
type InvoiceTermsReader interface {
	InvoiceTerms(ctx context.Context, tenantID tenant.ID) (termsDays, offsetMinutes int, err error)
}

// OutboxEnqueuer emits integration events the aggregate's own domain event
// cannot carry: OrderConfirmedV1 (line snapshot for Inventory) + OrderPackedV1
// (carrier logistics for Dispatch) hold derived data, so the confirming /
// packing handlers build them and enqueue here; the adapter writes to the
// shared outbox inside the active UoW tx (ADR 0063 §4).
type OutboxEnqueuer interface {
	// EnqueueInTx writes events to the outbox inside the active UoW tx (from
	// ctx via pg.TxFromContext). Errors if no tx is active — call only from
	// within a UoW.WithinTx closure.
	EnqueueInTx(ctx context.Context, events ...integrationevents.Event) error
}
