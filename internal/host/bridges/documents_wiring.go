// documents_wiring.go — the builder of the documents module: its repositories, the loader of each
// printed kind and the bridges those read through. The two binaries build it here and nowhere else.
package bridges

import (
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	companysettingsadapters "github.com/leadkart/leadkart-go/internal/companysettings/adapters"
	companysettingsquery "github.com/leadkart/leadkart-go/internal/companysettings/app/query"
	crmadapters "github.com/leadkart/leadkart-go/internal/crm/adapters"
	crmquery "github.com/leadkart/leadkart-go/internal/crm/app/query"
	dispatchadapters "github.com/leadkart/leadkart-go/internal/dispatch/adapters"
	dispatchquery "github.com/leadkart/leadkart-go/internal/dispatch/app/query"
	documentsadapters "github.com/leadkart/leadkart-go/internal/documents/adapters"
	documentsrender "github.com/leadkart/leadkart-go/internal/documents/adapters/render"
	documentsapp "github.com/leadkart/leadkart-go/internal/documents/app"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	documentsquery "github.com/leadkart/leadkart-go/internal/documents/app/query"
	"github.com/leadkart/leadkart-go/internal/documents/app/sources"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	identityadapters "github.com/leadkart/leadkart-go/internal/identity/adapters"
	identityquery "github.com/leadkart/leadkart-go/internal/identity/app/query"
	inventoryadapters "github.com/leadkart/leadkart-go/internal/inventory/adapters"
	inventoryquery "github.com/leadkart/leadkart-go/internal/inventory/app/query"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
	ordersquery "github.com/leadkart/leadkart-go/internal/orders/app/query"
	purchaseadapters "github.com/leadkart/leadkart-go/internal/purchase/adapters"
	purchasequery "github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"go.opentelemetry.io/otel"
)

// NewDocuments composes the documents module over store: the API's and the worker's pre-render's, so
// both print the same page.
func NewDocuments(cfg config.DocumentsConfig, tx *pg.Transactor, tree *identityadapters.ReportingTreePG,
	store documentsapp.ObjectStore, now func() time.Time,
) (documentsapp.Application, error) {
	pool := tx.Pool()
	kit, err := documentsrender.New()
	if err != nil {
		return documentsapp.Application{}, fmt.Errorf("document templates: %w", err)
	}
	var renderer documentsapp.PDFRenderer = documentsadapters.UnconfiguredRenderer{}
	if cfg.GotenbergURL != "" {
		renderer = documentsadapters.NewGotenberg(cfg.GotenbergURL, cfg.RenderTimeout, documentsadapters.NewRendererClient())
	}
	letterheads := newDocumentLetterheads(tx, store)
	return documentsapp.New(documentsapp.Deps{
		Files:       documentsadapters.NewFileRepository(tx),
		Renditions:  documentsadapters.NewRenditionRepository(tx),
		ShareLinks:  documentsadapters.NewShareLinkRepository(tx),
		Names:       NewMemberNames(tx),
		Store:       store,
		Renderer:    renderer,
		Pages:       kit,
		Kinds:       kind.Registered(),
		Loaders:     documentLoaders(tx, letterheads, now),
		Letterheads: letterheads,
		Labels: CopyLabels{Labels: companysettingsquery.NewCopyLabelsHandler(
			companysettingsadapters.NewDocumentSettingsRepository(pool, tx))},
		LeadTeam: tree,
		Now:      now,
		Meter:    otel.GetMeterProvider().Meter("leadkart/api"),
	}), nil
}

// newDocumentLetterheads reads the company's letterhead from the modules that own its parts.
func newDocumentLetterheads(tx *pg.Transactor, store documentsapp.ObjectStore) sources.Letterheads {
	pool := tx.Pool()
	bankAccounts := companysettingsadapters.NewBankAccountRepository(pool, tx)
	return sources.NewLetterheads(DocumentLetterhead{
		Company:  identityquery.NewCompanyProfileHandler(identityadapters.NewTenantRepository(pool, tx)),
		Licences: identityquery.NewValidLicencesHandler(identityadapters.NewCompanyLicenceRepository(tx)),
		Settings: companysettingsquery.NewPrintSettingsHandler(
			companysettingsadapters.NewDocumentSettingsRepository(pool, tx), bankAccounts),
	}, documentsquery.NewFileContentHandler(documentsadapters.NewFileRepository(tx), store))
}

// documentLoaders binds each printed kind to its loader, which reads the record and the company's
// letterhead from the owning modules through
func documentLoaders(tx *pg.Transactor, letterheads sources.Letterheads, now func() time.Time) printdoc.Loaders {
	pool := tx.Pool()
	bankAccounts := companysettingsadapters.NewBankAccountRepository(pool, tx)

	base := purchaseadapters.NewReader(pool, tx)
	purchases := DocumentPurchases{
		Suppliers: purchasequery.NewGetSupplierHandler(
			purchaseadapters.NewSupplierRepository(pool, tx), purchaseadapters.SupplierReader{Reader: base}),
		Orders: purchasequery.NewGetOrderHandler(
			purchaseadapters.NewPurchaseOrderRepository(pool, tx), purchaseadapters.OrderReader{Reader: base}, base),
		Bills:      purchasequery.NewGetBillHandler(purchaseadapters.NewBillRepository(pool, tx), base, NewMemberNames(tx), base),
		DebitNotes: purchasequery.NewGetDebitNoteHandler(purchaseadapters.NewDebitNoteRepository(pool, tx), base),
		Challans:   purchasequery.NewGetChallanHandler(purchaseadapters.NewJobWorkRepository(pool, tx), base),
		Batches: inventoryquery.NewGetBatchHandler(inventoryadapters.NewBatchRepository(pool, tx),
			inventoryadapters.NewPolicyReplicaRepository(pool, tx), now),
	}
	slips := ordersadapters.NewDepositSlipRepository(pool, tx)
	sales := documentSales(tx, now)

	return printdoc.Loaders{
		kind.PurchaseOrder:  sources.PurchaseOrder{Orders: purchases, Letterheads: letterheads},
		kind.DebitNote:      sources.DebitNote{Notes: purchases, Letterheads: letterheads},
		kind.JobWorkChallan: sources.JobWorkChallan{Challans: purchases, Letterheads: letterheads},
		kind.DepositSlip: sources.DepositSlip{
			Slips: DocumentDepositSlips{
				Slips:    ordersquery.NewGetDepositSlipHandler(slips, slips),
				Accounts: companysettingsquery.NewPrintBankAccountHandler(bankAccounts),
			},
			Letterheads: letterheads,
		},
		kind.Invoice:           sources.Invoice{Sales: sales, Letterheads: letterheads, QR: documentsrender.UPIQR},
		kind.CreditNote:        sources.CreditNote{Sales: sales, Letterheads: letterheads},
		kind.Receipt:           sources.Receipt{Sales: sales, Letterheads: letterheads},
		kind.PackingSlip:       sources.PackingSlip{Sales: sales, Letterheads: letterheads},
		kind.CustomerStatement: sources.CustomerStatement{Statements: sales, Letterheads: letterheads},
	}
}

func documentSales(tx *pg.Transactor, now func() time.Time) DocumentSales {
	pool := tx.Pool()
	orders := ordersadapters.NewOrderRepository(pool, tx)
	invoices := ordersadapters.NewInvoiceRepository(pool, tx)
	notes := ordersadapters.NewCreditNoteRepository(pool, tx)
	receipts := ordersadapters.NewReceiptRepository(pool, tx)
	applications := ordersadapters.NewCreditApplicationRepository(pool, tx)
	balances := ordersadapters.NewCreditBalances(pool, tx)
	leads := NewLeadAssignments(tx)
	directory := crmadapters.NewLeadDirectory(pool, tx)
	return DocumentSales{
		Invoices:    ordersquery.NewGetInvoiceHandler(orders, invoices, notes, leads),
		ByOrder:     ordersquery.NewGetInvoiceByOrderHandler(orders, invoices, notes, leads),
		CreditNotes: ordersquery.NewGetCreditNoteHandler(orders, invoices, notes, leads),
		Receipts: ordersquery.NewGetReceiptHandler(receipts, ordersadapters.NewAdvanceRefundRepository(pool, tx),
			ordersadapters.NewReceiptOrderEffectRepository(pool, tx), orders, leads,
			ordersquery.NewReceiptCancelOfferHandler(applications, balances, ordersadapters.NewOrderMoney(pool, tx)),
			ordersquery.WithCustomers(directory)),
		Applications: ordersquery.NewListCreditApplicationsHandler(ordersadapters.NewCreditReader(pool, tx), receipts, balances, leads),
		Notes: dispatchquery.NewGetConsignmentNoteHandler(dispatchadapters.NewConsignmentNoteRepository(pool, tx),
			dispatchquery.WithNames(ordersadapters.NewOrderNumbers(pool, tx), directory)),
		Customers: crmquery.NewLeadPartyHandler(crmadapters.NewLeadReads(pool, tx)),
		Statements: ordersquery.NewGetCustomerStatementHandler(ordersadapters.NewCreditReader(pool, tx), leads,
			ordersquery.WithPolicy(ordersadapters.NewPolicyReplicaRepository(pool, tx)),
			ordersquery.WithCustomers(directory), ordersquery.WithClock(now)),
	}
}
