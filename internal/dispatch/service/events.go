package service

import (
	"log/slog"
	"time"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/dispatch/adapters"
	"github.com/leadkart/leadkart-go/internal/dispatch/app/command"
	"github.com/leadkart/leadkart-go/internal/dispatch/ports/subscribers"
)

// NewEventHandlers are Dispatch's subscribers: the Orders events that create, settle, withdraw and
// cancel consignment notes.
func NewEventHandlers(pool *pgxpool.Pool, tx *pg.Transactor, log *slog.Logger) []cqrs.EventHandler {
	repo := adapters.NewConsignmentNoteRepository(pool, tx)
	// the latest reopen of each order, read and written under the order's note lock its writers take first
	reopens, lock := adapters.NewOrderReopenRepository(pool), adapters.NewOrderNotesLocker(pool)
	// the orders cancelled before their note existed (a late create of that note lands failed)
	cancellations := adapters.NewOrderCancellationRepository(pool)

	handlers := subscribers.Handlers(
		subscribers.NewOrderPackedIngestor(newCreate(pool, tx, time.Now)),
		subscribers.NewOrderCancelledSubscriber(command.NewCancelForOrderHandler(tx, repo, lock, cancellations, time.Now), log))
	handlers = append(handlers, subscribers.DispatchOutcomeHandlers(subscribers.NewDispatchOutcomeSubscriber(
		command.NewCompleteDispatchHandler(repo, time.Now),
		command.NewFailDispatchHandler(tx, repo, lock, reopens, time.Now)))...)
	handlers = append(handlers, subscribers.OrderReopenedHandlers(subscribers.NewOrderReopenedSubscriber(
		command.NewWithdrawForReopenHandler(tx, repo, lock, reopens)))...)
	// the value of each order's invoice, which the e-way rule reads
	return append(handlers, subscribers.InvoiceIssuedHandlers(subscribers.NewInvoiceIssuedSubscriber(
		command.NewRecordInvoiceValueHandler(tx, lock, adapters.NewOrderInvoiceRepository(pool))))...)
}
