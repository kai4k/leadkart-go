// wire_inventory.go — the composition root of the Inventory module (ADR 0061).

package main

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"

	"github.com/leadkart/leadkart-go/cmd/internal/bridges"
	"github.com/leadkart/leadkart-go/internal/common/refdata"

	inventoryadapters "github.com/leadkart/leadkart-go/internal/inventory/adapters"
	inventoryapp "github.com/leadkart/leadkart-go/internal/inventory/app"
	inventorycommand "github.com/leadkart/leadkart-go/internal/inventory/app/command"
	inventoryquery "github.com/leadkart/leadkart-go/internal/inventory/app/query"
	inventorysellability "github.com/leadkart/leadkart-go/internal/inventory/app/sellability"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"

	purchaseadapters "github.com/leadkart/leadkart-go/internal/purchase/adapters"
	purchasequery "github.com/leadkart/leadkart-go/internal/purchase/app/query"
)

// ----- Inventory wiring (ADR 0061 — Slice 1) -------------------------------

// wireInventory wires the Inventory Application from a pgxpool.
// Mirror of buildIdentityApp at a smaller scale — single bounded context,
// no JWT issuance / cache concerns.
//
// All inventory adapters share the same pgxpool + Transactor as identity
// per CLAUDE.md "Each module owns its Postgres schema. No cross-schema
// joins" — same connection pool, distinct schemas, distinct outboxes.
//
// The catalogue import kinds (products, batches) land through the import ledger and spend the
// per-company bulk budget, built once in main (imports): a zero importDeps (a fixture that imports
// nothing) leaves them unwired.
func wireInventory(deps hostDeps, imports importDeps) inventoryapp.Application {
	pool, tx, hybridCache := deps.Pool, deps.Tx, deps.Cache
	products := inventoryadapters.NewProductRepository(pool, tx)
	productReader := inventoryadapters.NewProductReader(pool, tx)
	batches := inventoryadapters.NewBatchRepository(pool, tx)
	movements := inventoryadapters.NewStockMovementRepository(pool, tx)
	gstDefaults := refdata.NewGstDefaultReaderPG(pool, hybridCache)
	// The company expiry rule (business day, cut-off, the one SQL bound) is read
	// from the Inventory replica of the policy; it joins the caller transaction.
	policyReplica := inventoryadapters.NewPolicyReplicaRepository(pool, tx)
	window := inventorysellability.NewResolver(policyReplica, time.Now)

	// Inventory aggregate-ID factories (Pure Domain refactor).
	newProductID := func() product.ID { return product.ID(ids.NewV7().String()) }
	newBatchID := func() batch.ID { return batch.ID(ids.NewV7().String()) }
	newMovementID := func() stockmovement.ID { return stockmovement.ID(ids.NewV7().String()) }

	inventory := inventoryapp.Application{
		Commands: inventoryapp.Commands{
			CreateProduct:     inventorycommand.NewCreateProductHandler(products, policyReplica, time.Now, newProductID),
			UpdateProduct:     inventorycommand.NewUpdateProductHandler(products, policyReplica, time.Now),
			DeactivateProduct: inventorycommand.NewDeactivateProductHandler(products, time.Now),
			ReactivateProduct: inventorycommand.NewReactivateProductHandler(products, time.Now),
			AddBatch:          inventorycommand.NewAddBatchHandler(tx, products, batches, movements, window, time.Now, newBatchID, newMovementID),
			LogStockMovement:  inventorycommand.NewLogStockMovementHandler(tx, batches, movements, window, time.Now, newMovementID),
			FillBatch:         inventorycommand.NewFillBatchHandler(batches, window, time.Now),
		},
		Queries: inventoryapp.Queries{
			GetProduct:               inventoryquery.NewGetProductHandler(productReader, window),
			ListProductsPage:         inventoryquery.NewListProductsPageHandler(productReader, window),
			CountProductsByStatus:    inventoryquery.NewCountProductsByStatusHandler(productReader),
			GetBatch:                 inventoryquery.NewGetBatchHandler(batches, window),
			ListBatchesByProduct:     inventoryquery.NewListBatchesByProductHandler(batches, window),
			ListBatchMovementsPage:   inventoryquery.NewListBatchMovementsPageHandler(movements),
			ListProductMovementsPage: inventoryquery.NewListProductMovementsPageHandler(inventoryadapters.NewProductMovementReader(pool, tx)),
			FefoBatches:              inventoryquery.NewFefoBatchesHandler(batches, window),
			ListProductCategories:    inventoryquery.NewListProductCategoriesHandler(inventoryadapters.NewProductCategoryReader(gstDefaults)),
			ScheduleUsage:            inventoryquery.NewScheduleUsageHandler(inventoryadapters.NewScheduleUsageReader(pool, tx)),
			GetPolicy:                inventoryquery.NewGetPolicyHandler(policyReplica),
		},
	}
	if imports.Ledger == nil || imports.Budget == nil {
		return inventory // unwired: Inventory serves no import route
	}
	// A batch's maker and a product's contract manufacturer resolve to Purchase's suppliers
	// through the chunk's transaction (ADR 0072).
	supplierFacts := bridges.SupplierFacts{Suppliers: purchasequery.NewSupplierFactsHandler(purchaseadapters.NewReader(pool, tx))}
	importProducts := inventorycommand.NewImportProductsHandler(tx, products, policyReplica, supplierFacts,
		imports.Ledger, inventoryadapters.NewOutboxEnqueuer(), imports.Budget, time.Now, newProductID, ids.NewV7)
	importBatches := inventorycommand.NewImportBatchesHandler(tx, batches, movements, policyReplica, supplierFacts,
		imports.Ledger, inventoryadapters.NewOutboxEnqueuer(), imports.Budget, time.Now, newBatchID, newMovementID, ids.NewV7)
	inventory.Commands.ImportProducts, inventory.Commands.ImportBatches = &importProducts, &importBatches
	return inventory
}
