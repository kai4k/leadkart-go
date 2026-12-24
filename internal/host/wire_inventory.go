// wire_inventory.go — the composition root of the Inventory module (ADR 0061).

package host

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"

	"github.com/leadkart/leadkart-go/internal/host/bridges"

	inventoryadapters "github.com/leadkart/leadkart-go/internal/inventory/adapters"
	inventoryapp "github.com/leadkart/leadkart-go/internal/inventory/app"
	inventorycommand "github.com/leadkart/leadkart-go/internal/inventory/app/command"
	inventoryquery "github.com/leadkart/leadkart-go/internal/inventory/app/query"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockchange"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockcount"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"

	purchaseadapters "github.com/leadkart/leadkart-go/internal/purchase/adapters"
	purchasequery "github.com/leadkart/leadkart-go/internal/purchase/app/query"
)

// ----- Inventory wiring (ADR 0061 — Slice 1) -------------------------------

// WireInventory wires the Inventory Application from a pgxpool.
// Mirror of buildIdentityApp at a smaller scale — single bounded context,
// no JWT issuance / cache concerns.
//
// All inventory adapters share the same pgxpool + Transactor as identity
// per CLAUDE.md "Each module owns its Postgres schema. No cross-schema
// joins" — same connection pool, distinct schemas, distinct outboxes.
//
// The catalogue import kinds (products, batches) land on their own keys, and hold their to-fix rows
// through the imports module's events (their routes spend the per-company bulk budget at the port).
func WireInventory(deps Deps) inventoryapp.Application {
	pool, tx := deps.Pool, deps.Tx
	products := inventoryadapters.NewProductRepository(pool, tx)
	productReader := inventoryadapters.NewProductReader(pool, tx)
	batches := inventoryadapters.NewBatchRepository(pool, tx)
	movements := inventoryadapters.NewStockMovementRepository(pool, tx)
	changes := inventoryadapters.NewStockChangeRepository(pool, tx)
	counts := inventoryadapters.NewStockCountRepository(pool, tx)
	// The company expiry rule (business day, cut-off, the one SQL bound) is read
	// from the Inventory replica of the policy; it joins the caller transaction.
	policyReplica := inventoryadapters.NewPolicyReplicaRepository(pool, tx)

	// Inventory aggregate-ID factories (Pure Domain refactor).
	newProductID := func() product.ID { return product.ID(ids.NewV7().String()) }
	newBatchID := func() batch.ID { return batch.ID(ids.NewV7().String()) }
	newMovementID := func() stockmovement.ID { return stockmovement.ID(ids.NewV7().String()) }
	newChangeID := func() stockchange.ID { return stockchange.ID(ids.NewV7().String()) }

	inventory := inventoryapp.Application{
		Commands: inventoryapp.Commands{
			CreateProduct:     inventorycommand.NewCreateProductHandler(products, policyReplica, time.Now, newProductID),
			UpdateProduct:     inventorycommand.NewUpdateProductHandler(products, policyReplica, time.Now),
			CorrectProduct:    inventorycommand.NewCorrectProductHandler(products, time.Now),
			DeactivateProduct: inventorycommand.NewDeactivateProductHandler(products, time.Now),
			ReactivateProduct: inventorycommand.NewReactivateProductHandler(products, time.Now),
			BulkProductState: inventorycommand.NewBulkProductStateHandler(
				inventorycommand.NewDeactivateProductHandler(products, time.Now),
				inventorycommand.NewReactivateProductHandler(products, time.Now)),
			AddBatch:           inventorycommand.NewAddBatchHandler(tx, products, batches, movements, policyReplica, time.Now, newBatchID, newMovementID),
			LogStockMovement:   inventorycommand.NewLogStockMovementHandler(tx, batches, movements, policyReplica, time.Now, newMovementID),
			RequestStockChange: inventorycommand.NewRequestStockChangeHandler(batches, changes, time.Now, newChangeID),
			DecideStockChange:  inventorycommand.NewDecideStockChangeHandler(tx, changes, batches, movements, policyReplica, time.Now, newMovementID),
			StartStockCount:    inventorycommand.NewStartStockCountHandler(counts, counts, time.Now, func() stockcount.ID { return stockcount.ID(ids.NewV7().String()) }),
			EnterStockCount:    inventorycommand.NewEnterStockCountHandler(tx, counts, batches),
			DecideStockCount:   inventorycommand.NewDecideStockCountHandler(tx, counts, batches, movements, policyReplica, time.Now, newMovementID),
			CorrectBatch:       inventorycommand.NewCorrectBatchHandler(batches, policyReplica, time.Now),
			FillBatch:          inventorycommand.NewFillBatchHandler(batches, policyReplica, time.Now),
		},
		Queries: inventoryapp.Queries{
			GetProduct:               inventoryquery.NewGetProductHandler(productReader, policyReplica, time.Now),
			ListProductsPage:         inventoryquery.NewListProductsPageHandler(productReader, policyReplica, time.Now),
			CountProductsByStatus:    inventoryquery.NewCountProductsByStatusHandler(productReader),
			GetBatch:                 inventoryquery.NewGetBatchHandler(batches, policyReplica, time.Now),
			ListBatchesByProduct:     inventoryquery.NewListBatchesByProductHandler(batches, policyReplica, time.Now),
			ListBatchRegister:        inventoryquery.NewListBatchRegisterHandler(inventoryadapters.NewBatchRegisterReader(pool, tx), policyReplica, time.Now),
			ListMovementRegister:     inventoryquery.NewListMovementRegisterHandler(inventoryadapters.NewMovementRegisterReader(pool, tx), policyReplica),
			ListBatchMovementsPage:   inventoryquery.NewListBatchMovementsPageHandler(movements),
			ListProductMovementsPage: inventoryquery.NewListProductMovementsPageHandler(inventoryadapters.NewProductMovementReader(pool, tx)),
			FefoBatches:              inventoryquery.NewFefoBatchesHandler(batches, policyReplica, time.Now),
			ListProductCategories:    inventoryquery.NewListProductCategoriesHandler(inventoryadapters.NewProductCategoryReader(pool)),
			ScheduleUsage:            inventoryquery.NewScheduleUsageHandler(inventoryadapters.NewScheduleUsageReader(pool, tx)),
			GetStockChange:           inventoryquery.NewGetStockChangeHandler(inventoryadapters.NewStockChangeReader(pool, tx), bridges.NewMemberNames(tx)),
			RebatchSources:           inventoryquery.NewRebatchSourcesHandler(inventoryadapters.NewStockChangeReader(pool, tx)),
			ListStockChanges:         inventoryquery.NewListStockChangesHandler(inventoryadapters.NewStockChangeReader(pool, tx), bridges.NewMemberNames(tx)),
			GetStockCount:            inventoryquery.NewGetStockCountHandler(inventoryadapters.NewStockCountReader(pool, tx), bridges.NewMemberNames(tx)),
			ListStockCounts:          inventoryquery.NewListStockCountsHandler(inventoryadapters.NewStockCountReader(pool, tx), bridges.NewMemberNames(tx)),
			GetPolicy:                inventoryquery.NewGetPolicyHandler(policyReplica),
			// JudgeReceipt answers, before a goods receipt is posted, which lines Inventory would refuse (X4E).
			JudgeReceipt: inventoryquery.NewJudgeReceiptHandler(inventoryadapters.NewReceiptFactsReader(tx, products, batches), policyReplica, time.Now),
		},
	}
	// A batch's maker and a product's contract manufacturer resolve to Purchase's suppliers
	// through the chunk's transaction (the trap ADR 0072 named, kept by ADR 0086, Decision 9).
	supplierFacts := bridges.SupplierFacts{Suppliers: purchasequery.NewSupplierFactsHandler(purchaseadapters.NewReader(pool, tx))}
	importProducts := inventorycommand.NewImportProductsHandler(tx, products, policyReplica, supplierFacts,
		deps.HeldRows, inventoryadapters.NewOutboxEnqueuer(), time.Now, newProductID, ids.NewV7)
	importBatches := inventorycommand.NewImportBatchesHandler(tx, batches, products, movements, policyReplica, supplierFacts,
		deps.HeldRows, inventoryadapters.NewOutboxEnqueuer(), time.Now, newBatchID, newMovementID, ids.NewV7)
	inventory.Commands.ImportProducts, inventory.Commands.ImportBatches = &importProducts, &importBatches
	linkMakers := inventorycommand.NewLinkMakersHandler(products, batches, supplierFacts, time.Now)
	inventory.Commands.LinkMakers = &linkMakers
	return inventory
}
