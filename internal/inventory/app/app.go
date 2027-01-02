// Package app holds the Inventory Application facade.
//
// Mirror of internal/identity/app per TDL Wild Workouts canonical
// layout: an Application{Commands, Queries} struct aggregates concrete
// handler structs as fields. HTTP + future event subscribers call
// `app.Commands.X.Handle(...)` directly — no service interface, no
// mediator.
package app

import (
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
)

// Application is the Inventory facade.
type Application struct {
	Commands Commands
	Queries  Queries
}

// Commands aggregates all Inventory command handlers.
type Commands struct {
	CreateProduct        command.CreateProductHandler
	UpdateProduct        command.UpdateProductHandler
	CorrectProduct       command.CorrectProductHandler
	DeactivateProduct    command.DeactivateProductHandler
	BulkProductState     command.BulkProductStateHandler
	ReactivateProduct    command.ReactivateProductHandler
	AddBatch             command.AddBatchHandler
	ReverseStockMovement command.ReverseStockMovementHandler
	ReverseStockCount    command.ReverseStockCountHandler
	LogStockMovement     command.LogStockMovementHandler
	// RequestStockChange and DecideStockChange are the two-person write-off and adjustment.
	RequestStockChange command.RequestStockChangeHandler
	DecideStockChange  command.DecideStockChangeHandler
	// The physical stock count: started, entered, then submitted, returned, posted or cancelled.
	StartStockCount  command.StartStockCountHandler
	EnterStockCount  command.EnterStockCountHandler
	DecideStockCount command.DecideStockCountHandler
	// CorrectBatch changes printed details typed wrong on a batch not yet committed.
	CorrectBatch command.CorrectBatchHandler
	// BlockBatch and UnblockBatch stop a recalled batch and let it go again.
	BlockBatch   command.BlockBatchHandler
	UnblockBatch command.BlockBatchHandler
	// FillBatch fills the printed fields an import left missing on a batch (fill-only).
	FillBatch command.FillBatchHandler
	// ImportProducts and ImportBatches land one chunk of a workbook import row by row (ADR 0081). Nil
	// until the composition root wires them with the ledger and the bulk import budget: Inventory then
	// serves no import route.
	ImportProducts *command.ImportProductsHandler
	ImportBatches  *command.ImportBatchesHandler
	// LinkMakers links the products that named a supplier as their maker before it landed, when it lands (the
	// maker relink subscriber; ADR 0081/0084). Nil until the composition root wires it.
	LinkMakers *command.LinkMakersHandler
}

// Queries aggregates all Inventory query handlers.
type Queries struct {
	GetProduct            query.GetProductHandler
	ListProductsPage      query.ListProductsPageHandler
	CountProductsByStatus query.CountProductsByStatusHandler
	GetBatch              query.GetBatchHandler
	ListBatchesByProduct  query.ListBatchesByProductHandler
	// ListBatchRegister is every batch of the company (the batch register).
	ListBatchRegister query.ListBatchRegisterHandler
	// StockReports are the stock summary, the stock on a day and the near-expiry reports.
	StockReports query.StockReports
	// ListMovementRegister is the stock movements of the whole company (the movement register).
	ListMovementRegister   query.ListMovementRegisterHandler
	ListBatchMovementsPage query.ListBatchMovementsPageHandler
	// ListProductMovementsPage is the ledger of a whole product across its batches (C-5).
	ListProductMovementsPage query.ListProductMovementsPageHandler
	FefoBatches              query.FefoBatchesHandler
	PickingList              query.PickingListHandler
	ListProductCategories    query.ListProductCategoriesHandler
	// GetPolicy reads the replica of the company commerce policy (ADR 0070).
	ScheduleUsage    query.ScheduleUsageHandler
	GetPolicy        query.GetPolicyHandler
	GetStockChange   query.GetStockChangeHandler
	ListStockChanges query.ListStockChangesHandler
	RebatchSources   query.RebatchSourcesHandler
	GetStockCount    query.GetStockCountHandler
	ListStockCounts  query.ListStockCountsHandler
	// JudgeReceipt answers which lines of a goods receipt Inventory would refuse, by the rule the receipt
	// step runs (design X4E §3). Purchase asks it before it posts.
	JudgeReceipt query.JudgeReceiptHandler
}
