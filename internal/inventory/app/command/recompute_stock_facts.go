package command

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

// StockFactsStore writes the per-product stock facts from the live batches.
type StockFactsStore interface {
	Recompute(ctx context.Context, tenantID tenant.ID, productIDs []product.ID, batchIDs []batch.ID) error
}

// RecomputeStockFactsCommand names what changed: products, or batches whose products changed.
type RecomputeStockFactsCommand struct {
	TenantID   tenant.ID
	ProductIDs []product.ID
	BatchIDs   []batch.ID
}

// RecomputeStockFactsHandler brings the stock facts of the named products up to date. It writes a
// projection, so running it again changes nothing.
type RecomputeStockFactsHandler struct {
	store StockFactsStore
}

// NewRecomputeStockFactsHandler wires the handler.
func NewRecomputeStockFactsHandler(store StockFactsStore) RecomputeStockFactsHandler {
	if store == nil {
		panic("command: NewRecomputeStockFactsHandler store required")
	}
	return RecomputeStockFactsHandler{store: store}
}

// Handle recomputes. A command that names nothing does nothing.
func (h RecomputeStockFactsHandler) Handle(ctx context.Context, cmd RecomputeStockFactsCommand) error {
	if cmd.TenantID == "" {
		return errors.New("recompute stock facts: tenant id required")
	}
	if len(cmd.ProductIDs) == 0 && len(cmd.BatchIDs) == 0 {
		return nil
	}
	if err := h.store.Recompute(ctx, cmd.TenantID, cmd.ProductIDs, cmd.BatchIDs); err != nil {
		return fmt.Errorf("recompute stock facts: %w", err)
	}
	return nil
}
