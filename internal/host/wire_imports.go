// wire_imports.go — the composition root of the imports module (the import log, ADR 0080, and the
// Import inbox, ADR 0081), built by its service package. The API serves the reads
// and the row edit and dismissal; the worker records the chunks and projects them into the inbox. Each
// per-row kind's module keeps its own keys and retries its own rows (design 2026-12-12 §4.2.3).
package host

import (
	importsapp "github.com/leadkart/leadkart-go/internal/imports/app"
	importsservice "github.com/leadkart/leadkart-go/internal/imports/service"
	inventoryapp "github.com/leadkart/leadkart-go/internal/inventory/app"
	ordersapp "github.com/leadkart/leadkart-go/internal/orders/app"
	purchaseapp "github.com/leadkart/leadkart-go/internal/purchase/app"
)

// WireImports wires the imports module over the host's pool and clock.
func WireImports(deps Deps) importsapp.Application {
	return importsservice.NewApplication(deps.Pool, deps.Tx, deps.Now)
}

// ImportingApps are the imports module and the modules whose workbook kinds land through it (ADR 0081),
// as the API serves them.
type ImportingApps struct {
	Imports   importsapp.Application
	Inventory inventoryapp.Application
	Orders    ordersapp.Application
	Purchase  purchaseapp.Application
}

// WireImporting is the one composition of the imports module with the per-row kinds' modules: the
// imports module, then Inventory, Orders and Purchase. main and the http fixtures build them here and
// nowhere else.
func WireImporting(deps Deps) ImportingApps {
	return ImportingApps{
		Imports:   WireImports(deps),
		Inventory: WireInventory(deps),
		Orders:    WireOrders(deps),
		Purchase:  WirePurchase(deps),
	}
}
