package subscribers

import (
	"context"
	"fmt"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	inventoryevents "github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
)

// The handler names are CI-stable. DO NOT rename.
const (
	HandlerStockFactsProductsRegistered = "inventory.subscribers.StockFactsProductsRegistered"
	HandlerStockFactsProductsImported   = "inventory.subscribers.StockFactsProductsImported"
	HandlerStockFactsBatchesRegistered  = "inventory.subscribers.StockFactsBatchesRegistered"
	HandlerStockFactsBatchesImported    = "inventory.subscribers.StockFactsBatchesImported"
	HandlerStockFactsBatchFilled        = "inventory.subscribers.StockFactsBatchFilled"
	HandlerStockFactsMovementLogged     = "inventory.subscribers.StockFactsMovementLogged"
	HandlerStockFactsProductDeactivated = "inventory.subscribers.StockFactsProductDeactivated"
	HandlerStockFactsProductReactivated = "inventory.subscribers.StockFactsProductReactivated"
)

type stockFactsRecomputer interface {
	Handle(ctx context.Context, cmd command.RecomputeStockFactsCommand) error
}

// StockFactsSubscriber keeps each product's stock facts (inventory.product_stock_facts) current from
// Inventory's own events: every product gets a row when it is registered or imported, and every batch
// registration, fill and movement (reserve, ship, quarantine and the rest each log one) recomputes it.
//
// arch-test:idempotency-via-aggregate-state — the facts are recomputed from the live batches, so a
// redelivery, or a late one, writes what is true now.
type StockFactsSubscriber struct {
	recompute stockFactsRecomputer
}

// NewStockFactsSubscriber wires the subscriber.
func NewStockFactsSubscriber(recompute stockFactsRecomputer) *StockFactsSubscriber {
	if recompute == nil {
		panic("subscribers: NewStockFactsSubscriber handler required")
	}
	return &StockFactsSubscriber{recompute: recompute}
}

// HandleProductsRegistered gives registered products their row.
func (s *StockFactsSubscriber) HandleProductsRegistered(ctx context.Context, evt *inventoryevents.ProductsRegisteredV1) error {
	ids := make([]uuid.UUID, len(evt.Items))
	for i, it := range evt.Items {
		ids[i] = it.ProductID
	}
	return s.products(ctx, evt.TenantIDClaim, ids...)
}

// HandleProductsImported gives imported products their row.
func (s *StockFactsSubscriber) HandleProductsImported(ctx context.Context, evt *inventoryevents.ProductsImportedV1) error {
	return s.products(ctx, evt.TenantIDClaim, evt.ProductIDs...)
}

// HandleBatchesRegistered recomputes the products of registered batches.
func (s *StockFactsSubscriber) HandleBatchesRegistered(ctx context.Context, evt *inventoryevents.BatchesRegisteredV1) error {
	ids := make([]uuid.UUID, len(evt.Items))
	for i, it := range evt.Items {
		ids[i] = it.ProductID
	}
	return s.products(ctx, evt.TenantIDClaim, ids...)
}

// HandleBatchesImported recomputes the products of an import chunk's batches; the event names batches only.
func (s *StockFactsSubscriber) HandleBatchesImported(ctx context.Context, evt *inventoryevents.BatchesImportedV1) error {
	ids := make([]batch.ID, len(evt.BatchIDs))
	for i, id := range evt.BatchIDs {
		ids[i] = batch.ID(id.String())
	}
	return s.run(ctx, evt.TenantIDClaim, command.RecomputeStockFactsCommand{BatchIDs: ids})
}

// HandleBatchFilled recomputes after a batch's expiry or purchase price is filled in.
func (s *StockFactsSubscriber) HandleBatchFilled(ctx context.Context, evt *inventoryevents.BatchFilledV1) error {
	return s.products(ctx, evt.TenantIDClaim, evt.ProductID)
}

// HandleMovementLogged recomputes after a stock movement.
func (s *StockFactsSubscriber) HandleMovementLogged(ctx context.Context, evt *inventoryevents.StockMovementLoggedV1) error {
	return s.products(ctx, evt.TenantIDClaim, evt.ProductID)
}

// HandleProductDeactivated recomputes a deactivated product.
func (s *StockFactsSubscriber) HandleProductDeactivated(ctx context.Context, evt *inventoryevents.ProductDeactivatedV1) error {
	return s.products(ctx, evt.TenantIDClaim, evt.ProductID)
}

// HandleProductReactivated recomputes a reactivated product.
func (s *StockFactsSubscriber) HandleProductReactivated(ctx context.Context, evt *inventoryevents.ProductReactivatedV1) error {
	return s.products(ctx, evt.TenantIDClaim, evt.ProductID)
}

func (s *StockFactsSubscriber) products(ctx context.Context, tenantID uuid.UUID, ids ...uuid.UUID) error {
	out := make([]product.ID, len(ids))
	for i, id := range ids {
		out[i] = product.ID(id.String())
	}
	return s.run(ctx, tenantID, command.RecomputeStockFactsCommand{ProductIDs: out})
}

func (s *StockFactsSubscriber) run(ctx context.Context, tenantID uuid.UUID, cmd command.RecomputeStockFactsCommand) error {
	if err := checkEnvelope(ctx, "stock facts", tenantID); err != nil {
		return err
	}
	cmd.TenantID = tenant.ID(tenantID.String())
	if err := s.recompute.Handle(ctx, cmd); err != nil {
		return fmt.Errorf("inventory stock facts: %w", err)
	}
	return nil
}

// StockFactsHandlers returns the cqrs handlers that keep the stock facts. A nil subscriber is skipped.
func StockFactsHandlers(sub *StockFactsSubscriber) []cqrs.EventHandler {
	if sub == nil {
		return nil
	}
	// Replay-safe: a recompute reads the batches as they are now, and a lost one leaves a product's
	// sort values stale until its next movement.
	handlers := []cqrs.EventHandler{
		cqrs.NewEventHandler(HandlerStockFactsProductsRegistered, sub.HandleProductsRegistered),
		cqrs.NewEventHandler(HandlerStockFactsProductsImported, sub.HandleProductsImported),
		cqrs.NewEventHandler(HandlerStockFactsBatchesRegistered, sub.HandleBatchesRegistered),
		cqrs.NewEventHandler(HandlerStockFactsBatchesImported, sub.HandleBatchesImported),
		cqrs.NewEventHandler(HandlerStockFactsBatchFilled, sub.HandleBatchFilled),
		cqrs.NewEventHandler(HandlerStockFactsMovementLogged, sub.HandleMovementLogged),
		cqrs.NewEventHandler(HandlerStockFactsProductDeactivated, sub.HandleProductDeactivated),
		cqrs.NewEventHandler(HandlerStockFactsProductReactivated, sub.HandleProductReactivated),
	}
	for i := range handlers {
		handlers[i] = messaging.ReplaySafe(handlers[i])
	}
	return handlers
}
