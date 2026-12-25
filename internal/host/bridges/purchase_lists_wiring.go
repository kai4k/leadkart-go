package bridges

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	purchaseadapters "github.com/leadkart/leadkart-go/internal/purchase/adapters"
	purchaseapp "github.com/leadkart/leadkart-go/internal/purchase/app"
	purchasequery "github.com/leadkart/leadkart-go/internal/purchase/app/query"
)

// NewPurchaseLists builds the queries the export job writes files from: the API serves them too and only
// they are set; now dates the list's default day.
func NewPurchaseLists(tx *pg.Transactor, now func() time.Time) purchaseapp.Application {
	reader := purchaseadapters.BillReader{Reader: purchaseadapters.NewReader(tx.Pool(), tx)}
	return purchaseapp.Application{Now: now, Queries: purchaseapp.Queries{
		ListSuppliers:    purchasequery.NewListSuppliersHandler(purchaseadapters.SupplierReader(reader)),
		ListOrders:       purchasequery.NewListOrdersHandler(purchaseadapters.OrderReader(reader)),
		ListReceipts:     purchasequery.NewListReceiptsHandler(purchaseadapters.ReceiptReader(reader)),
		ListBills:        purchasequery.NewListBillsHandler(reader),
		ListDebitNotes:   purchasequery.NewListDebitNotesHandler(purchaseadapters.DebitNoteReader(reader)),
		ListPayments:     purchasequery.NewListPaymentsHandler(purchaseadapters.PaymentReader(reader)),
		ListMaterials:    purchasequery.NewListMaterialsHandler(purchaseadapters.MaterialReader(reader)),
		ListChallans:     purchasequery.NewListChallansHandler(purchaseadapters.JobWorkReader(reader)),
		ListPayables:     purchasequery.NewListPayablesHandler(reader),
		PurchaseRegister: purchasequery.NewPurchaseRegisterHandler(reader.Reader),
		PurchaseLines:    purchasequery.NewPurchaseLinesHandler(reader.Reader),
		ITCSummary:       purchasequery.NewCreditSummaryHandler(reader.Reader),
		MSMEOutstanding:  purchasequery.NewMSMEOutstandingHandler(reader.Reader),
	}}
}
