package bridges

import (
	"context"
	"errors"
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	inventoryquery "github.com/leadkart/leadkart-go/internal/inventory/app/query"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	ordersquery "github.com/leadkart/leadkart-go/internal/orders/app/query"
)

// ProductFacts binds the orders reports' product port to Inventory's GetProductHandler.
type ProductFacts struct {
	Query inventoryquery.GetProductHandler
}

var _ ordersquery.ProductFactsReader = ProductFacts{}

// ProductFacts implements [ordersquery.ProductFactsReader].
func (b ProductFacts) ProductFacts(ctx context.Context, tid tenancy.ID, ids []string) (map[string]ordersquery.ProductFact, error) {
	out := make(map[string]ordersquery.ProductFact, len(ids))
	// shortcut: one read per distinct product sold, add a batch query when a report's product count makes it slow
	for _, id := range ids {
		v, err := b.Query.Handle(ctx, inventoryquery.GetProductQuery{TenantID: tid, ProductID: product.ID(id)})
		if errors.Is(err, product.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("product facts: %w", err)
		}
		out[id] = ordersquery.ProductFact{Manufacturer: v.Manufacturer, DrugSchedule: v.DrugScheduleLabel}
	}
	return out, nil
}
