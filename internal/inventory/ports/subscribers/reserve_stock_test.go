package subscribers

import (
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	ordersevents "github.com/leadkart/leadkart-go/internal/orders/integrationevents"
	"github.com/stretchr/testify/require"
	"testing"
)

// aggregateLines is the only non-trivial mapping in the reserve subscriber:
// it must sum quantities per product (a duplicate product across order lines
// reserves once against the shared available pool) while preserving
// first-seen order for deterministic FEFO planning.
func TestAggregateLines_SumsByProductPreservingOrder(t *testing.T) {
	t.Parallel()
	lines := aggregateLines([]ordersevents.OrderLineItem{
		{ProductID: "prod-a", Quantity: 5, UnitSalePaise: 9000},
		{ProductID: "prod-b", Quantity: 3, UnitSalePaise: 4000},
		{ProductID: "prod-a", Quantity: 7, UnitSalePaise: 9500},
	})
	require.Len(t, lines, 2)
	require.Equal(t, product.ID("prod-a"), lines[0].ProductID)
	require.Equal(t, int64(12), lines[0].Quantity)
	require.Equal(t, int64(9500), lines[0].UnitSalePaise, "the highest rate the product sells at: every unit's MRP must cover it")
	require.Equal(t, product.ID("prod-b"), lines[1].ProductID)
	require.Equal(t, int64(3), lines[1].Quantity)
	require.Equal(t, int64(4000), lines[1].UnitSalePaise)
}

func TestAggregateLines_EmptyItemsYieldsNoLines(t *testing.T) {
	t.Parallel()
	require.Empty(t, aggregateLines(nil))
}

// Free units are reserved with the billed ones.
func TestAggregateLines_AddsFreeUnits(t *testing.T) {
	t.Parallel()
	lines := aggregateLines([]ordersevents.OrderLineItem{{ProductID: "p", Quantity: 10, FreeQuantity: 1}})
	require.Equal(t, int64(11), lines[0].Quantity)
}
