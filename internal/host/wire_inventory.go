// wire_inventory.go — the composition root of the Inventory module (ADR 0061).

package host

import (
	"github.com/leadkart/leadkart-go/internal/host/bridges"
	inventoryapp "github.com/leadkart/leadkart-go/internal/inventory/app"
	inventoryservice "github.com/leadkart/leadkart-go/internal/inventory/service"
	purchaseadapters "github.com/leadkart/leadkart-go/internal/purchase/adapters"
	purchasequery "github.com/leadkart/leadkart-go/internal/purchase/app/query"
)

// WireInventory builds the Inventory application (internal/inventory/service) with the real bridges to
// its neighbours.
func WireInventory(deps Deps) inventoryapp.Application {
	return inventoryservice.NewApplication(deps.Pool, deps.Tx, inventoryservice.Neighbours{
		Members: bridges.NewMemberNames(deps.Tx),
		// Purchase's suppliers, read through the chunk's transaction.
		Suppliers: bridges.SupplierFacts{Suppliers: purchasequery.NewSupplierFactsHandler(purchaseadapters.NewReader(deps.Pool, deps.Tx))},
		HeldRows:  deps.HeldRows,
	})
}
