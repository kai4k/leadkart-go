// wire_documents.go — the composition root of the documents module (ADR 0091): its object store.

package host

import (
	"context"
	"fmt"

	"go.opentelemetry.io/otel"

	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/objectstore"
	companysettingsadapters "github.com/leadkart/leadkart-go/internal/companysettings/adapters"
	companysettingsquery "github.com/leadkart/leadkart-go/internal/companysettings/app/query"
	documentsadapters "github.com/leadkart/leadkart-go/internal/documents/adapters"
	documentsrender "github.com/leadkart/leadkart-go/internal/documents/adapters/render"
	documentsapp "github.com/leadkart/leadkart-go/internal/documents/app"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	documentsquery "github.com/leadkart/leadkart-go/internal/documents/app/query"
	"github.com/leadkart/leadkart-go/internal/documents/app/sources"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/host/bridges"
	identityadapters "github.com/leadkart/leadkart-go/internal/identity/adapters"
	identityquery "github.com/leadkart/leadkart-go/internal/identity/app/query"
	inventoryadapters "github.com/leadkart/leadkart-go/internal/inventory/adapters"
	inventoryquery "github.com/leadkart/leadkart-go/internal/inventory/app/query"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
	ordersquery "github.com/leadkart/leadkart-go/internal/orders/app/query"
	purchaseadapters "github.com/leadkart/leadkart-go/internal/purchase/adapters"
	purchasequery "github.com/leadkart/leadkart-go/internal/purchase/app/query"
)

// wireObjectStore builds the documents' object store. In production it also checks the bucket keeps
// what is written for the legal period (Object Lock, compliance mode), and the process does not start
// when it does not. A development run with no store configured gets one whose calls fail.
func wireObjectStore(ctx context.Context, cfg config.AppConfig) (documentsapp.ObjectStore, error) {
	if cfg.ObjectStore.Endpoint == "" {
		return objectstore.Unconfigured{}, nil
	}
	store, err := objectstore.NewS3(cfg.ObjectStore)
	if err != nil {
		return nil, err
	}
	if cfg.Env == config.EnvProduction {
		if err := store.CheckRetention(ctx, cfg.ObjectStore.RetentionYears); err != nil {
			return nil, fmt.Errorf("object store: %w", err)
		}
	}
	return store, nil
}

// wireAPIDocuments composes the module over the configured object store.
func wireAPIDocuments(ctx context.Context, cfg config.AppConfig, deps Deps) (documentsapp.Application, error) {
	store, err := wireObjectStore(ctx, cfg)
	if err != nil {
		return documentsapp.Application{}, err
	}
	return WireDocuments(cfg.Documents, deps, store)
}

// WireDocuments composes the documents module over store. No kind has a loader yet, so nothing is
// printed with the company's copy labels yet.
func WireDocuments(cfg config.DocumentsConfig, deps Deps, store documentsapp.ObjectStore) (documentsapp.Application, error) {
	kit, err := documentsrender.New()
	if err != nil {
		return documentsapp.Application{}, fmt.Errorf("document templates: %w", err)
	}
	var renderer documentsapp.PDFRenderer = documentsadapters.UnconfiguredRenderer{}
	if cfg.GotenbergURL != "" {
		renderer = documentsadapters.NewGotenberg(cfg.GotenbergURL, cfg.RenderTimeout, documentsadapters.NewRendererClient())
	}
	letterheads := newDocumentLetterheads(deps, store)
	return documentsapp.New(documentsapp.Deps{
		Files:       documentsadapters.NewFileRepository(deps.Tx),
		Renditions:  documentsadapters.NewRenditionRepository(deps.Tx),
		ShareLinks:  documentsadapters.NewShareLinkRepository(deps.Tx),
		Names:       bridges.NewMemberNames(deps.Tx),
		Store:       store,
		Renderer:    renderer,
		Pages:       kit,
		Kinds:       kind.Registered(),
		Loaders:     documentLoaders(deps, letterheads),
		Letterheads: letterheads,
		Labels: bridges.CopyLabels{Labels: companysettingsquery.NewCopyLabelsHandler(
			companysettingsadapters.NewDocumentSettingsRepository(deps.Pool, deps.Tx))},
		LeadTeam: NewProductionHierarchyReader(deps.Tx),
		Now:      deps.Now,
		Meter:    otel.GetMeterProvider().Meter("leadkart/api"),
	}), nil
}

// newDocumentLetterheads reads the company's letterhead from the modules that own its parts.
func newDocumentLetterheads(deps Deps, store documentsapp.ObjectStore) sources.Letterheads {
	pool, tx := deps.Pool, deps.Tx
	bankAccounts := companysettingsadapters.NewBankAccountRepository(pool, tx)
	return sources.NewLetterheads(bridges.DocumentLetterhead{
		Company:  identityquery.NewCompanyProfileHandler(identityadapters.NewTenantRepository(pool, tx)),
		Licences: identityquery.NewValidLicencesHandler(identityadapters.NewCompanyLicenceRepository(tx)),
		Settings: companysettingsquery.NewPrintSettingsHandler(
			companysettingsadapters.NewDocumentSettingsRepository(pool, tx), bankAccounts),
	}, documentsquery.NewFileContentHandler(documentsadapters.NewFileRepository(tx), store))
}

// documentLoaders binds each printed kind to its loader, which reads the record and the company's
// letterhead from the owning modules through bridges.
func documentLoaders(deps Deps, letterheads sources.Letterheads) printdoc.Loaders {
	pool, tx := deps.Pool, deps.Tx
	bankAccounts := companysettingsadapters.NewBankAccountRepository(pool, tx)

	base := purchaseadapters.NewReader(pool, tx)
	purchases := bridges.DocumentPurchases{
		Suppliers: purchasequery.NewGetSupplierHandler(
			purchaseadapters.NewSupplierRepository(pool, tx), purchaseadapters.SupplierReader{Reader: base}),
		Orders: purchasequery.NewGetOrderHandler(
			purchaseadapters.NewPurchaseOrderRepository(pool, tx), purchaseadapters.OrderReader{Reader: base}, base),
		Bills:      purchasequery.NewGetBillHandler(purchaseadapters.NewBillRepository(pool, tx), base, bridges.NewMemberNames(tx), base),
		DebitNotes: purchasequery.NewGetDebitNoteHandler(purchaseadapters.NewDebitNoteRepository(pool, tx), base),
		Challans:   purchasequery.NewGetChallanHandler(purchaseadapters.NewJobWorkRepository(pool, tx), base),
		Batches: inventoryquery.NewGetBatchHandler(inventoryadapters.NewBatchRepository(pool, tx),
			inventoryadapters.NewPolicyReplicaRepository(pool, tx), deps.Now),
	}
	slips := ordersadapters.NewDepositSlipRepository(pool, tx)

	return printdoc.Loaders{
		kind.PurchaseOrder:  sources.PurchaseOrder{Orders: purchases, Letterheads: letterheads},
		kind.DebitNote:      sources.DebitNote{Notes: purchases, Letterheads: letterheads},
		kind.JobWorkChallan: sources.JobWorkChallan{Challans: purchases, Letterheads: letterheads},
		kind.DepositSlip: sources.DepositSlip{
			Slips: bridges.DocumentDepositSlips{
				Slips:    ordersquery.NewGetDepositSlipHandler(slips, slips),
				Accounts: companysettingsquery.NewPrintBankAccountHandler(bankAccounts),
			},
			Letterheads: letterheads,
		},
	}
}
