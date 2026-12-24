package bridges

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	purchaseadapters "github.com/leadkart/leadkart-go/internal/purchase/adapters"
	purchaseapp "github.com/leadkart/leadkart-go/internal/purchase/app"
	purchasequery "github.com/leadkart/leadkart-go/internal/purchase/app/query"
)

// NewPurchaseLists builds the Payables list. The API serves it and the worker writes its export file, so
// only that query is set; now dates the list's default day.
func NewPurchaseLists(tx *pg.Transactor, now func() time.Time) purchaseapp.Application {
	reader := purchaseadapters.BillReader{Reader: purchaseadapters.NewReader(tx.Pool(), tx)}
	return purchaseapp.Application{Now: now, Queries: purchaseapp.Queries{ListPayables: purchasequery.NewListPayablesHandler(reader)}}
}
