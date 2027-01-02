// Package service builds the Inventory module: what the hosts run and what the component tests
// drive (ADR 0062). The host passes the neighbours' bridges, a test passes fakes.
package service

import (
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/inventory/adapters"
	"github.com/leadkart/leadkart-go/internal/inventory/app"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockchange"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockcount"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
)

// Neighbours is what Inventory asks of the other modules.
type Neighbours struct {
	Members   query.MemberNameResolver
	Suppliers command.SupplierFactsReader
	HeldRows  command.HeldRowReader
}

// NewApplication wires the Inventory application over one pool and its transactor.
func NewApplication(pool *pgxpool.Pool, tx *pg.Transactor, n Neighbours) app.Application {
	now := time.Now
	products := adapters.NewProductRepository(pool, tx)
	productReader := adapters.NewProductReader(pool, tx)
	batches := adapters.NewBatchRepository(pool, tx)
	movements := adapters.NewStockMovementRepository(pool, tx)
	changes := adapters.NewStockChangeRepository(pool, tx)
	counts := adapters.NewStockCountRepository(pool, tx)
	// The company expiry rule (business day, cut-off, the one SQL bound) is read
	// from the Inventory replica of the policy; it joins the caller transaction.
	policyReplica := adapters.NewPolicyReplicaRepository(pool, tx)

	// Inventory aggregate-ID factories (Pure Domain refactor).
	newProductID := func() product.ID { return product.ID(ids.NewV7().String()) }
	newBatchID := func() batch.ID { return batch.ID(ids.NewV7().String()) }
	newMovementID := func() stockmovement.ID { return stockmovement.ID(ids.NewV7().String()) }
	newChangeID := func() stockchange.ID { return stockchange.ID(ids.NewV7().String()) }

	inventory := app.Application{
		Commands: app.Commands{
			CreateProduct:     command.NewCreateProductHandler(products, policyReplica, now, newProductID),
			UpdateProduct:     command.NewUpdateProductHandler(products, policyReplica, now),
			CorrectProduct:    command.NewCorrectProductHandler(products, now),
			DeactivateProduct: command.NewDeactivateProductHandler(products, now),
			ReactivateProduct: command.NewReactivateProductHandler(products, now),
			BulkProductState: command.NewBulkProductStateHandler(
				command.NewDeactivateProductHandler(products, now),
				command.NewReactivateProductHandler(products, now)),
			AddBatch:             command.NewAddBatchHandler(tx, products, batches, movements, policyReplica, now, newBatchID, newMovementID),
			LogStockMovement:     command.NewLogStockMovementHandler(tx, batches, movements, policyReplica, now, newMovementID),
			RequestStockChange:   command.NewRequestStockChangeHandler(batches, changes, now, newChangeID),
			DecideStockChange:    command.NewDecideStockChangeHandler(tx, changes, batches, movements, policyReplica, now, newMovementID),
			StartStockCount:      command.NewStartStockCountHandler(counts, counts, now, func() stockcount.ID { return stockcount.ID(ids.NewV7().String()) }),
			EnterStockCount:      command.NewEnterStockCountHandler(tx, counts, batches),
			ReverseStockMovement: command.NewReverseStockMovementHandler(tx, batches, movements, changes, policyReplica, now, newMovementID, newChangeID),
			ReverseStockCount:    command.NewReverseStockCountHandler(tx, counts, movements, changes, now, newChangeID),
			DecideStockCount:     command.NewDecideStockCountHandler(tx, counts, batches, movements, policyReplica, now, newMovementID),
			CorrectBatch:         command.NewCorrectBatchHandler(batches, policyReplica, now),
			BlockBatch:           command.NewBlockBatchHandler(batches, now),
			UnblockBatch:         command.NewUnblockBatchHandler(batches, now),
			FillBatch:            command.NewFillBatchHandler(batches, policyReplica, now),
		},
		Queries: app.Queries{
			GetProduct:               query.NewGetProductHandler(productReader, policyReplica, now),
			ListProductsPage:         query.NewListProductsPageHandler(productReader, policyReplica, now),
			CountProductsByStatus:    query.NewCountProductsByStatusHandler(productReader),
			GetBatch:                 query.NewGetBatchHandler(batches, policyReplica, now),
			ListBatchesByProduct:     query.NewListBatchesByProductHandler(batches, policyReplica, now),
			ListBatchRegister:        query.NewListBatchRegisterHandler(adapters.NewBatchRegisterReader(pool, tx), policyReplica, now),
			StockReports:             query.NewStockReports(adapters.NewStockLedgerReader(pool, tx), policyReplica, now),
			ListMovementRegister:     query.NewListMovementRegisterHandler(adapters.NewMovementRegisterReader(pool, tx), movements, policyReplica),
			ListBatchMovementsPage:   query.NewListBatchMovementsPageHandler(movements),
			ListProductMovementsPage: query.NewListProductMovementsPageHandler(adapters.NewProductMovementReader(pool, tx), movements),
			FefoBatches:              query.NewFefoBatchesHandler(batches, policyReplica, now),
			PickingList:              query.NewPickingListHandler(movements),
			ListProductCategories:    query.NewListProductCategoriesHandler(adapters.NewProductCategoryReader(pool)),
			ScheduleUsage:            query.NewScheduleUsageHandler(adapters.NewScheduleUsageReader(pool, tx)),
			GetStockChange:           query.NewGetStockChangeHandler(adapters.NewStockChangeReader(pool, tx), n.Members),
			RebatchSources:           query.NewRebatchSourcesHandler(adapters.NewStockChangeReader(pool, tx)),
			ListStockChanges:         query.NewListStockChangesHandler(adapters.NewStockChangeReader(pool, tx), n.Members),
			GetStockCount:            query.NewGetStockCountHandler(adapters.NewStockCountReader(pool, tx), n.Members),
			ListStockCounts:          query.NewListStockCountsHandler(adapters.NewStockCountReader(pool, tx), n.Members),
			GetPolicy:                query.NewGetPolicyHandler(policyReplica),
			// JudgeReceipt answers, before a goods receipt is posted, which lines Inventory would refuse (X4E).
			JudgeReceipt: query.NewJudgeReceiptHandler(adapters.NewReceiptFactsReader(tx, products, batches), policyReplica, now),
		},
	}
	// A batch's maker and a product's contract manufacturer resolve to Purchase's suppliers
	// through the chunk's transaction (the trap ADR 0072 named, kept by ADR 0086, Decision 9).
	importProducts := command.NewImportProductsHandler(tx, products, policyReplica, n.Suppliers,
		n.HeldRows, adapters.NewOutboxEnqueuer(), now, newProductID, ids.NewV7)
	importBatches := command.NewImportBatchesHandler(tx, batches, products, movements, policyReplica, n.Suppliers,
		n.HeldRows, adapters.NewOutboxEnqueuer(), now, newBatchID, newMovementID, ids.NewV7)
	inventory.Commands.ImportProducts, inventory.Commands.ImportBatches = &importProducts, &importBatches
	linkMakers := command.NewLinkMakersHandler(products, batches, n.Suppliers, now)
	inventory.Commands.LinkMakers = &linkMakers
	return inventory
}
