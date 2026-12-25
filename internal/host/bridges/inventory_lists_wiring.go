package bridges

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	inventoryadapters "github.com/leadkart/leadkart-go/internal/inventory/adapters"
	inventoryapp "github.com/leadkart/leadkart-go/internal/inventory/app"
	inventoryquery "github.com/leadkart/leadkart-go/internal/inventory/app/query"
)

// NewInventoryLists builds the medicine list and the batch register and the stock reports, for the worker that writes their
// export files; only those queries are set.
func NewInventoryLists(tx *pg.Transactor, now func() time.Time) inventoryapp.Application {
	pool := tx.Pool()
	policy := inventoryadapters.NewPolicyReplicaRepository(pool, tx)
	return inventoryapp.Application{
		Queries: inventoryapp.Queries{
			StockReports:      inventoryquery.NewStockReports(inventoryadapters.NewStockLedgerReader(pool, tx), policy, now),
			ListProductsPage:  inventoryquery.NewListProductsPageHandler(inventoryadapters.NewProductReader(pool, tx), policy, now),
			ListBatchRegister: inventoryquery.NewListBatchRegisterHandler(inventoryadapters.NewBatchRegisterReader(pool, tx), policy, now),
		},
	}
}
