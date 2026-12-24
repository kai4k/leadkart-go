//go:build integration

package hosttest

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	crmadapters "github.com/leadkart/leadkart-go/internal/crm/adapters"
	crmapp "github.com/leadkart/leadkart-go/internal/crm/app"
	crmcommand "github.com/leadkart/leadkart-go/internal/crm/app/command"
	crmsubscribers "github.com/leadkart/leadkart-go/internal/crm/ports/subscribers"
	"github.com/leadkart/leadkart-go/internal/host"
	importsinbox "github.com/leadkart/leadkart-go/internal/imports/domain/inbox"
	importsevents "github.com/leadkart/leadkart-go/internal/imports/integrationevents"
	importsports "github.com/leadkart/leadkart-go/internal/imports/ports"
	inventoryapp "github.com/leadkart/leadkart-go/internal/inventory/app"
	inventorycommand "github.com/leadkart/leadkart-go/internal/inventory/app/command"
	inventorysubscribers "github.com/leadkart/leadkart-go/internal/inventory/ports/subscribers"
	ordersapp "github.com/leadkart/leadkart-go/internal/orders/app"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
	orderssubscribers "github.com/leadkart/leadkart-go/internal/orders/ports/subscribers"
	purchasecommand "github.com/leadkart/leadkart-go/internal/purchase/app/command"
	purchasesubscribers "github.com/leadkart/leadkart-go/internal/purchase/ports/subscribers"
)

// conformanceOpts shape the world a test needs.
type ConformanceOpts struct {
	// wrapInbox wraps the inbox the import log's apply writes (a test fails the apply where a crash would).
	WrapInbox func(importsinbox.Repository) importsinbox.Repository
	// oneConnection serves the importing modules and the import log's apply from a pool of one connection:
	// a step that needs a second connection while it holds the first never returns (the message
	// router and forwarder keep their own pool: the broker needs a connection beside its handler's).
	OneConnection bool
	// ownerChunksOnly runs CRM's owner relink on its own import chunks only, not on Identity's member events: a
	// test of the chunk's side of the race sees no other path claim.
	OwnerChunksOnly bool
}

// conformanceRig is a world: the API, the import log and every module's held-rows-released subscriber.
type ConformanceRig struct {
	F     HTTPFixture
	Owner RegisteredTenant
	// inventory is Inventory's subscriber, so a test can deliver a release to it again.
	Inventory *inventorysubscribers.HeldRowsReleasedSubscriber
	// relinks counts the supplier chunks Inventory's maker relink has handled (a test waits on it to see a link NOT happen).
	Relinks atomic.Int64
	// ownerRelinked holds what the owner relink has consumed (ownerRelinkKey): a test waits on it to see a claim
	// NOT happen.
	ownerRelinked sync.Map
	// importPool is the pool the importing modules run on.
	ImportPool *pgxpool.Pool
	// cancelRequests aborts the rig's requests in flight (and every later one).
	CancelRequests func()

	mu       sync.Mutex
	released []importsevents.HeldRowsReleasedV1
}

// releasedOf is the releases the rig has seen of kind.
func (r *ConformanceRig) ReleasedOf(kind string) []importsevents.HeldRowsReleasedV1 {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []importsevents.HeldRowsReleasedV1
	for _, e := range r.released {
		if e.Kind == kind {
			out = append(out, e)
		}
	}
	return out
}

// newConformanceRig serves every per-row kind and the Import inbox, and runs the import log and the
// kinds' held-rows-released subscribers on the outbox, as the API and worker run them.
func NewConformanceRig(t *testing.T, opts ConformanceOpts) *ConformanceRig {
	t.Helper()
	var crm crmapp.Application
	var orders ordersapp.Application
	var apps host.ImportingApps
	var importPool *pgxpool.Pool
	fx, _ := newHTTPChainFixtureWith(t, nil, func(pool *pgxpool.Pool, _ host.IdentityWiring) (crmapp.Application, ordersapp.Application, []host.ServerOption) {
		importPool = pool
		if opts.OneConnection {
			importPool = onePoolOf(t, pool)
		}
		deps := DepsOf(importPool, time.Now)
		apps = host.WireImporting(deps)
		crm, orders = host.WireCrm(deps), apps.Orders
		return crm, orders, []host.ServerOption{host.WithPurchase(apps.Purchase), host.WithImports(apps.Imports)}
	}, func(*pgxpool.Pool) inventoryapp.Application { return apps.Inventory }) // the one Inventory the cascade retries through
	abort := make(chan struct{})
	var once sync.Once
	fx.abort = abort
	rig := &ConformanceRig{F: fx, ImportPool: importPool, CancelRequests: func() { once.Do(func() { close(abort) }) }}
	rig.Inventory = inventorysubscribers.NewHeldRowsReleasedSubscriber(apps.Inventory.Commands.ImportProducts, apps.Inventory.Commands.ImportBatches, SilentLogger())
	cascade := [][]cqrs.EventHandler{
		inventorysubscribers.Handlers(nil, nil, nil, rig.Inventory, nil, nil, nil, nil, nil),
		inventorysubscribers.MakerRelinkHandlers(inventorysubscribers.NewMakerRelinkSubscriber(countingLinker{apps.Inventory.Commands.LinkMakers, &rig.Relinks}, SilentLogger())),
		crmsubscribers.HeldRowsReleasedHandlers(crmsubscribers.NewHeldRowsReleasedSubscriber(*crm.Commands.ImportCustomers, SilentLogger()).WithLeads(*crm.Commands.ImportLeads).WithFollowUps(*crm.Commands.ImportFollowUps)),
		crmsubscribers.LeadProjectionHandlers(crmsubscribers.NewLeadProjectionSubscriber(crmadapters.NewLeadProjectionPG(importPool, pg.NewTransactor(importPool)))),
		newDistributionHandlers(importPool),
		crmsubscribers.ImportedLeadStepsHandlers(newImportedLeadSteps(importPool)),                // the lead's note and reminder, as the worker runs them
		ownerRelinkHandlers(newOwnerRelink(importPool), opts.OwnerChunksOnly, &rig.ownerRelinked), // lane OW, as the worker runs it
		orderssubscribers.Handlers(nil, nil, nil, nil, nil, orderssubscribers.NewHeldRowsReleasedSubscriber(orders.Commands.ImportCustomerAccounts, orders.Commands.ImportOpeningReceivables, SilentLogger())),
		purchasesubscribers.HeldRowsReleasedHandlers(purchasesubscribers.NewHeldRowsReleasedSubscriber(*apps.Purchase.Commands.ImportSuppliers, *apps.Purchase.Commands.ImportOpeningPayables, SilentLogger())),
		{cqrs.NewEventHandler("conformance-release-recorder", func(_ context.Context, e *importsevents.HeldRowsReleasedV1) error {
			rig.mu.Lock()
			defer rig.mu.Unlock()
			rig.released = append(rig.released, *e)
			return nil
		})},
	}
	var also []cqrs.EventHandler
	for _, h := range cascade {
		also = append(also, h...)
	}
	rig.Owner = fx.RegisterAndLogin(t, "conf")
	var applyPool *pgxpool.Pool
	if opts.OneConnection {
		applyPool = importPool // the log's apply joins the same one connection; the router and forwarder keep their own
	}
	runImportLogOver(t, fx, opts.WrapInbox, applyPool, also...)
	return rig
}

// onePoolOf is a pool of pool's database and role holding one connection.
func onePoolOf(t *testing.T, pool *pgxpool.Pool) *pgxpool.Pool {
	t.Helper()
	cfg := pool.Config()
	cfg.MaxConns, cfg.MinConns = 1, 0
	one, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatalf("one-connection pool: %v", err)
	}
	t.Cleanup(one.Close)
	return one
}

// post sends one chunk as the owner, under a fresh command id.
func (r *ConformanceRig) Post(t *testing.T, path string, body any) []bulkimport.Landed {
	t.Helper()
	res := r.F.DoWithHeaders(t, http.MethodPost, path, r.Owner.AccessToken, body, map[string]string{"X-Command-Id": uuid.NewString(), "X-Forwarded-For": "198.51.100.32"})
	r.F.WantStatus(t, path, res, http.StatusOK)
	return DecodeInto[LandedAnswer](t, res.Body).Results
}

// waitCreated waits until the import's log line counts created.
func (r *ConformanceRig) WaitCreated(t *testing.T, what string, imp uuid.UUID, created int) {
	t.Helper()
	WaitFor(t, what, func() bool {
		res := r.F.Do(t, http.MethodGet, "/api/v1/imports/"+imp.String(), r.Owner.AccessToken, nil)
		return res.Status == http.StatusOK && DecodeInto[InboxLogLine](t, res.Body).CreatedCount == created
	})
}

// openInboxRow waits for the open inbox row of kind and key and returns it.
func OpenInboxRow(t *testing.T, f HTTPFixture, token, kind, key string) importsports.InboxRowSummaryDto {
	t.Helper()
	var row importsports.InboxRowSummaryDto
	WaitFor(t, "the open "+kind+" row "+key, func() bool {
		r := f.Do(t, http.MethodGet, "/api/v1/imports/inbox?kind="+kind+"&status=open&page_size=100", token, nil)
		if r.Status != http.StatusOK {
			return false
		}
		for _, it := range DecodeInto[importsports.ListInboxResponse](t, r.Body).Items {
			if it.SourceKey == key {
				row = it
				return true
			}
		}
		return false
	})
	return row
}

// fixAndRetry edits the held row's payload field to value, then lands the row again through the
// owning module's retry route; it answers the retry's result.
func FixAndRetry(t *testing.T, f HTTPFixture, token string, row importsports.InboxRowSummaryDto, retryPath, field, value string) bulkimport.Landed {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(row.Payload, &payload); err != nil {
		t.Fatalf("payload: %v", err)
	}
	payload[field] = value
	hdr := func() map[string]string {
		return map[string]string{"X-Command-Id": uuid.NewString(), "X-Forwarded-For": "198.51.100.31"}
	}
	r := f.DoWithHeaders(t, http.MethodPatch, "/api/v1/imports/inbox/"+row.ID, token, map[string]any{"version": row.Version, "payload": payload}, hdr())
	f.WantStatus(t, "edit the held row", r, http.StatusOK)
	edited := DecodeInto[importsports.InboxRowDto](t, r.Body)
	r = f.DoWithHeaders(t, http.MethodPost, retryPath, token, map[string]any{"row_id": row.ID, "version": edited.Version}, hdr())
	f.WantStatus(t, retryPath, r, http.StatusOK)
	return DecodeInto[struct {
		Result bulkimport.Landed `json:"result"`
	}](t, r.Body).Result
}

func WantLanded(t *testing.T, what string, got bulkimport.Landed) {
	t.Helper()
	if got.State != bulkimport.StateCreated && got.State != bulkimport.StateIncomplete {
		t.Fatalf("%s = %+v, want it landed", what, got)
	}
}

// productsToBatches holds product P9 (no name) with batch B1 waiting for it, fixes P9 in the inbox and
// retries it through Inventory's route; the cascade lands B1. It answers B1's import and its stock.
func (r *ConformanceRig) ProductsToBatches(t *testing.T) (impB uuid.UUID) {
	t.Helper()
	c := CatalogClient{F: r.F, Owner: r.Owner}
	impP, impB := uuid.New(), uuid.New()
	WantCatalogStates(t, "products", c.Products(t, impP,
		inventorycommand.ImportProductRow{Key: "P1", Name: "NEMOCIN 250"},
		inventorycommand.ImportProductRow{Key: "P9", Name: ""}), bulkimport.StateIncomplete, bulkimport.StateToFix)
	WantCatalogStates(t, "batches", c.Batches(t, impB,
		inventorycommand.ImportBatchRow{Key: "B1", ProductKey: "P9", BatchNumber: "NB1", Expiry: "2099-03", MRP: "120.50",
			PurchasePrice: "80", OpeningStock: "10", ManufacturerName: "Medisun Labs", ManufacturingLicenceNumber: "ML-1"}), bulkimport.StateToFix)
	row := OpenInboxRow(t, r.F, r.Owner.AccessToken, "products", "P9")
	WantLanded(t, "the retried product", FixAndRetry(t, r.F, r.Owner.AccessToken, row, "/api/v1/inventory/products/bulk/retry", "name", "NEMOCIN 500"))
	r.WaitCreated(t, "the batch landed by the cascade", impB, 1)
	return impB
}

// customersToReceivables holds customer C1 (no name) with its account and a bill waiting; the inbox
// retry lands the customer through CRM's route and the cascade lands the account, then the bill.
func (r *ConformanceRig) CustomersToReceivables(t *testing.T) {
	t.Helper()
	impC, impA, impR := uuid.New(), uuid.New(), uuid.New()
	r.Post(t, "/api/v1/crm/customers/bulk", bulkimport.LandingRequest[crmcommand.ImportCustomerRow]{
		ImportID: impC, FileName: "c.xlsx", LastChunk: true, Rows: []crmcommand.ImportCustomerRow{{Key: "C1", Name: ""}}})
	r.Post(t, "/api/v1/orders/customer-accounts/bulk", bulkimport.LandingRequest[orderscommand.ImportCustomerAccountRow]{
		ImportID: impA, FileName: "c.xlsx", LastChunk: true, Rows: []orderscommand.ImportCustomerAccountRow{{Key: "C1", CreditLimit: "50000", TermsDays: "30"}}})
	r.Post(t, "/api/v1/orders/opening-receivables/bulk", bulkimport.LandingRequest[orderscommand.ImportOpeningReceivableRow]{
		ImportID: impR, FileName: "c.xlsx", LastChunk: true, Rows: []orderscommand.ImportOpeningReceivableRow{
			{Key: "C1|INV-1", PartyKey: "C1", BillNumber: "INV-1", BillDate: "2026-04-10", BillAmount: "3000", OpenAmount: "2500"}}})
	row := OpenInboxRow(t, r.F, r.Owner.AccessToken, "customers", "C1")
	WantLanded(t, "the retried customer", FixAndRetry(t, r.F, r.Owner.AccessToken, row, "/api/v1/crm/customers/bulk/retry", "name", "Sharma Medicals"))
	r.WaitCreated(t, "the account landed by the cascade", impA, 1)
	r.WaitCreated(t, "the bill landed by the cascade", impR, 1)
}

// suppliersToPayables holds supplier S9 (no name) with a bill owed to it waiting; the inbox retry lands
// the supplier through Purchase's route and the cascade lands the payable (Purchase's own kinds). A
// product that names a held supplier as its maker lands at once and is linked when the supplier lands
// (maker_relink_integration_test.go); a batch never waits on a supplier key.
func (r *ConformanceRig) SuppliersToPayables(t *testing.T) {
	t.Helper()
	impS, impB := uuid.New(), uuid.New()
	sup := r.Post(t, SuppliersBulkURL, bulkimport.LandingRequest[purchasecommand.ImportSupplierRow]{
		ImportID: impS, FileName: "s.xlsx", LastChunk: true, Rows: []purchasecommand.ImportSupplierRow{
			{Key: "S9", Name: "", State: "27", DrugLicence: BulkDrugLicence}}})
	WantCatalogStates(t, "suppliers", sup, bulkimport.StateToFix)
	pay := r.Post(t, "/api/v1/purchase/opening-payables/bulk", bulkimport.LandingRequest[purchasecommand.ImportOpeningPayableRow]{
		ImportID: impB, FileName: "b.xlsx", LastChunk: true, Rows: []purchasecommand.ImportOpeningPayableRow{
			{Key: "S9|BILL-1", PartyKey: "S9", BillNumber: "BILL-1", BillDate: "2026-04-10", BillAmount: "3000", OpenAmount: "2500"}}})
	WantCatalogStates(t, "payables", pay, bulkimport.StateToFix)
	row := OpenInboxRow(t, r.F, r.Owner.AccessToken, "suppliers", "S9")
	WantLanded(t, "the retried supplier", FixAndRetry(t, r.F, r.Owner.AccessToken, row, "/api/v1/purchase/suppliers/bulk/retry", "name", "Medisun Labs"))
	r.WaitCreated(t, "the payable landed by the cascade", impB, 1)
}
