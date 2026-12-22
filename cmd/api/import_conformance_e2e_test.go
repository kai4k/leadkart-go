//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); the log's router and forwarder
// stop with the test (runImportLog); the one-connection test bounds each step with a watchdog (within).
//
// arch-test:no-synctest — HTTP round trips, Postgres and the outbox on the real clock.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	crmadapters "github.com/leadkart/leadkart-go/internal/crm/adapters"
	crmapp "github.com/leadkart/leadkart-go/internal/crm/app"
	crmcommand "github.com/leadkart/leadkart-go/internal/crm/app/command"
	crmsubscribers "github.com/leadkart/leadkart-go/internal/crm/ports/subscribers"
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

// The Import inbox follows the kinds' chunk events and holds no key of its own (design 2026-12-12
// §4.2.3): a held row is landed again by its owning module's own POST …/bulk/retry, and what that lands
// releases the rows waiting on it through imports.held_rows_released.v1, each module retrying its own.
// These tests run that path whole: the module routes, the outbox, the import log and the cascade.

// conformanceOpts shape the world a test needs.
type conformanceOpts struct {
	// wrapInbox wraps the inbox the import log's apply writes (a test fails the apply where a crash would).
	wrapInbox func(importsinbox.Repository) importsinbox.Repository
	// oneConnection serves the importing modules and the import log's apply from a pool of one connection:
	// a step that needs a second connection while it holds the first never returns (the message
	// router and forwarder keep their own pool: the broker needs a connection beside its handler's).
	oneConnection bool
	// ownerChunksOnly runs CRM's owner relink on its own import chunks only, not on Identity's member events: a
	// test of the chunk's side of the race sees no other path claim.
	ownerChunksOnly bool
}

// conformanceRig is a world: the API, the import log and every module's held-rows-released subscriber.
type conformanceRig struct {
	f     e2eFixture
	owner registeredTenant
	// inventory is Inventory's subscriber, so a test can deliver a release to it again.
	inventory *inventorysubscribers.HeldRowsReleasedSubscriber
	// relinks counts the supplier chunks Inventory's maker relink has handled (a test waits on it to see a link NOT happen).
	relinks atomic.Int64
	// ownerRelinked holds what the owner relink has consumed (ownerRelinkKey): a test waits on it to see a claim
	// NOT happen.
	ownerRelinked sync.Map
	// importPool is the pool the importing modules run on.
	importPool *pgxpool.Pool
	// cancelRequests aborts the rig's requests in flight (and every later one).
	cancelRequests func()

	mu       sync.Mutex
	released []importsevents.HeldRowsReleasedV1
}

// releasedOf is the releases the rig has seen of kind.
func (r *conformanceRig) releasedOf(kind string) []importsevents.HeldRowsReleasedV1 {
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
func newConformanceRig(t *testing.T, opts conformanceOpts) *conformanceRig {
	t.Helper()
	var crm crmapp.Application
	var orders ordersapp.Application
	var apps importingApps
	var importPool *pgxpool.Pool
	fx, _ := newE2EChainFixtureWith(t, nil, func(pool *pgxpool.Pool, _ identityWiring) (crmapp.Application, ordersapp.Application, []serverOption) {
		importPool = pool
		if opts.oneConnection {
			importPool = onePoolOf(t, pool)
		}
		deps := depsOf(importPool, time.Now)
		apps = wireImporting(deps)
		crm, orders = wireCrm(deps), apps.Orders
		return crm, orders, []serverOption{withPurchase(apps.Purchase), withImports(apps.Imports)}
	}, func(*pgxpool.Pool) inventoryapp.Application { return apps.Inventory }) // the one Inventory the cascade retries through
	abort := make(chan struct{})
	var once sync.Once
	fx.abort = abort
	rig := &conformanceRig{f: fx, importPool: importPool, cancelRequests: func() { once.Do(func() { close(abort) }) }}
	rig.inventory = inventorysubscribers.NewHeldRowsReleasedSubscriber(apps.Inventory.Commands.ImportProducts, apps.Inventory.Commands.ImportBatches, silentLogger())
	cascade := [][]cqrs.EventHandler{
		inventorysubscribers.Handlers(nil, nil, nil, rig.inventory, nil, nil, nil),
		inventorysubscribers.MakerRelinkHandlers(inventorysubscribers.NewMakerRelinkSubscriber(countingLinker{apps.Inventory.Commands.LinkMakers, &rig.relinks}, silentLogger())),
		crmsubscribers.HeldRowsReleasedHandlers(crmsubscribers.NewHeldRowsReleasedSubscriber(*crm.Commands.ImportCustomers, silentLogger()).WithLeads(*crm.Commands.ImportLeads).WithFollowUps(*crm.Commands.ImportFollowUps)),
		crmsubscribers.LeadProjectionHandlers(crmsubscribers.NewLeadProjectionSubscriber(crmadapters.NewLeadProjectionPG(importPool, pg.NewTransactor(importPool)))),
		newDistributionHandlers(importPool),
		crmsubscribers.ImportedLeadStepsHandlers(newImportedLeadSteps(importPool)),                // the lead's note and reminder, as the worker runs them
		ownerRelinkHandlers(newOwnerRelink(importPool), opts.ownerChunksOnly, &rig.ownerRelinked), // lane OW, as the worker runs it
		orderssubscribers.Handlers(nil, nil, nil, nil, nil, orderssubscribers.NewHeldRowsReleasedSubscriber(orders.Commands.ImportCustomerAccounts, orders.Commands.ImportOpeningReceivables, silentLogger())),
		purchasesubscribers.HeldRowsReleasedHandlers(purchasesubscribers.NewHeldRowsReleasedSubscriber(*apps.Purchase.Commands.ImportSuppliers, *apps.Purchase.Commands.ImportOpeningPayables, silentLogger())),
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
	rig.owner = fx.registerAndLogin(t, "conf")
	var applyPool *pgxpool.Pool
	if opts.oneConnection {
		applyPool = importPool // the log's apply joins the same one connection; the router and forwarder keep their own
	}
	runImportLogOver(t, fx, opts.wrapInbox, applyPool, also...)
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

// within runs step on the test goroutine under a watchdog: after d the rig's requests are cancelled (a
// request cancelled by its client cancels the server's context, and a handler blocked on a connection it
// cannot get returns), the step fails on its own, and the test reports what timed out.
func within(t *testing.T, d time.Duration, what string, r *conformanceRig, step func()) {
	t.Helper()
	if boundedStep(d, r, step) {
		t.Errorf("%s did not return in %s: it waits for a connection it cannot get", what, d)
	}
}

// boundedStep runs step, cancelling the rig's requests after d; it answers whether d passed first.
func boundedStep(d time.Duration, r *conformanceRig, step func()) (timedOut bool) {
	var fired atomic.Bool
	timer := time.AfterFunc(d, func() {
		fired.Store(true)
		r.cancelRequests()
	})
	defer timer.Stop()
	step()
	return fired.Load()
}

// post sends one chunk as the owner, under a fresh command id.
func (r *conformanceRig) post(t *testing.T, path string, body any) []bulkimport.Landed {
	t.Helper()
	res := r.f.doWithHeaders(t, http.MethodPost, path, r.owner.AccessToken, body, map[string]string{"X-Command-Id": uuid.NewString(), "X-Forwarded-For": "198.51.100.32"})
	r.f.wantStatus(t, path, res, http.StatusOK)
	return decodeInto[landedAnswer](t, res.body).Results
}

// waitCreated waits until the import's log line counts created.
func (r *conformanceRig) waitCreated(t *testing.T, what string, imp uuid.UUID, created int) {
	t.Helper()
	waitFor(t, what, func() bool {
		res := r.f.do(t, http.MethodGet, "/api/v1/imports/"+imp.String(), r.owner.AccessToken, nil)
		return res.status == http.StatusOK && decodeInto[inboxLogLine](t, res.body).CreatedCount == created
	})
}

// openInboxRow waits for the open inbox row of kind and key and returns it.
func openInboxRow(t *testing.T, f e2eFixture, token, kind, key string) importsports.InboxRowSummaryDto {
	t.Helper()
	var row importsports.InboxRowSummaryDto
	waitFor(t, "the open "+kind+" row "+key, func() bool {
		r := f.do(t, http.MethodGet, "/api/v1/imports/inbox?kind="+kind+"&status=open&page_size=100", token, nil)
		if r.status != http.StatusOK {
			return false
		}
		for _, it := range decodeInto[importsports.ListInboxResponse](t, r.body).Items {
			if it.SourceKey == key {
				row = it
				return true
			}
		}
		return false
	})
	return row
}

// inboxRows lists the inbox rows of kind in status.
func inboxRows(t *testing.T, f e2eFixture, token, kind, status string) []importsports.InboxRowSummaryDto {
	t.Helper()
	r := f.do(t, http.MethodGet, "/api/v1/imports/inbox?kind="+kind+"&status="+status+"&page_size=100", token, nil)
	f.wantStatus(t, "list the inbox", r, http.StatusOK)
	return decodeInto[importsports.ListInboxResponse](t, r.body).Items
}

// fixAndRetry edits the held row's payload field to value, then lands the row again through the
// owning module's retry route; it answers the retry's result.
func fixAndRetry(t *testing.T, f e2eFixture, token string, row importsports.InboxRowSummaryDto, retryPath, field, value string) bulkimport.Landed {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(row.Payload, &payload); err != nil {
		t.Fatalf("payload: %v", err)
	}
	payload[field] = value
	hdr := func() map[string]string {
		return map[string]string{"X-Command-Id": uuid.NewString(), "X-Forwarded-For": "198.51.100.31"}
	}
	r := f.doWithHeaders(t, http.MethodPatch, "/api/v1/imports/inbox/"+row.ID, token, map[string]any{"version": row.Version, "payload": payload}, hdr())
	f.wantStatus(t, "edit the held row", r, http.StatusOK)
	edited := decodeInto[importsports.InboxRowDto](t, r.body)
	r = f.doWithHeaders(t, http.MethodPost, retryPath, token, map[string]any{"row_id": row.ID, "version": edited.Version}, hdr())
	f.wantStatus(t, retryPath, r, http.StatusOK)
	return decodeInto[struct {
		Result bulkimport.Landed `json:"result"`
	}](t, r.body).Result
}

func wantLanded(t *testing.T, what string, got bulkimport.Landed) {
	t.Helper()
	if got.State != bulkimport.StateCreated && got.State != bulkimport.StateIncomplete {
		t.Fatalf("%s = %+v, want it landed", what, got)
	}
}

// productsToBatches holds product P9 (no name) with batch B1 waiting for it, fixes P9 in the inbox and
// retries it through Inventory's route; the cascade lands B1. It answers B1's import and its stock.
func (r *conformanceRig) productsToBatches(t *testing.T) (impB uuid.UUID) {
	t.Helper()
	c := catalogClient{f: r.f, owner: r.owner}
	impP, impB := uuid.New(), uuid.New()
	wantCatalogStates(t, "products", c.products(t, impP,
		inventorycommand.ImportProductRow{Key: "P1", Name: "NEMOCIN 250"},
		inventorycommand.ImportProductRow{Key: "P9", Name: ""}), bulkimport.StateIncomplete, bulkimport.StateToFix)
	wantCatalogStates(t, "batches", c.batches(t, impB,
		inventorycommand.ImportBatchRow{Key: "B1", ProductKey: "P9", BatchNumber: "NB1", Expiry: "2099-03", MRP: "120.50",
			PurchasePrice: "80", OpeningStock: "10", ManufacturerName: "Medisun Labs", ManufacturingLicenceNumber: "ML-1"}), bulkimport.StateToFix)
	row := openInboxRow(t, r.f, r.owner.AccessToken, "products", "P9")
	wantLanded(t, "the retried product", fixAndRetry(t, r.f, r.owner.AccessToken, row, "/api/v1/inventory/products/bulk/retry", "name", "NEMOCIN 500"))
	r.waitCreated(t, "the batch landed by the cascade", impB, 1)
	return impB
}

// customersToReceivables holds customer C1 (no name) with its account and a bill waiting; the inbox
// retry lands the customer through CRM's route and the cascade lands the account, then the bill.
func (r *conformanceRig) customersToReceivables(t *testing.T) {
	t.Helper()
	impC, impA, impR := uuid.New(), uuid.New(), uuid.New()
	r.post(t, "/api/v1/crm/customers/bulk", bulkimport.LandingRequest[crmcommand.ImportCustomerRow]{
		ImportID: impC, FileName: "c.xlsx", LastChunk: true, Rows: []crmcommand.ImportCustomerRow{{Key: "C1", Name: ""}}})
	r.post(t, "/api/v1/orders/customer-accounts/bulk", bulkimport.LandingRequest[orderscommand.ImportCustomerAccountRow]{
		ImportID: impA, FileName: "c.xlsx", LastChunk: true, Rows: []orderscommand.ImportCustomerAccountRow{{Key: "C1", CreditLimit: "50000", TermsDays: "30"}}})
	r.post(t, "/api/v1/orders/opening-receivables/bulk", bulkimport.LandingRequest[orderscommand.ImportOpeningReceivableRow]{
		ImportID: impR, FileName: "c.xlsx", LastChunk: true, Rows: []orderscommand.ImportOpeningReceivableRow{
			{Key: "C1|INV-1", PartyKey: "C1", BillNumber: "INV-1", BillDate: "2026-04-10", BillAmount: "3000", OpenAmount: "2500"}}})
	row := openInboxRow(t, r.f, r.owner.AccessToken, "customers", "C1")
	wantLanded(t, "the retried customer", fixAndRetry(t, r.f, r.owner.AccessToken, row, "/api/v1/crm/customers/bulk/retry", "name", "Sharma Medicals"))
	r.waitCreated(t, "the account landed by the cascade", impA, 1)
	r.waitCreated(t, "the bill landed by the cascade", impR, 1)
}

// suppliersToPayables holds supplier S9 (no name) with a bill owed to it waiting; the inbox retry lands
// the supplier through Purchase's route and the cascade lands the payable (Purchase's own kinds). A
// product that names a held supplier as its maker lands at once and is linked when the supplier lands
// (maker_relink_e2e_test.go); a batch never waits on a supplier key.
func (r *conformanceRig) suppliersToPayables(t *testing.T) {
	t.Helper()
	impS, impB := uuid.New(), uuid.New()
	sup := r.post(t, suppliersBulkURL, bulkimport.LandingRequest[purchasecommand.ImportSupplierRow]{
		ImportID: impS, FileName: "s.xlsx", LastChunk: true, Rows: []purchasecommand.ImportSupplierRow{
			{Key: "S9", Name: "", State: "27", DrugLicence: bulkDrugLicence}}})
	wantCatalogStates(t, "suppliers", sup, bulkimport.StateToFix)
	pay := r.post(t, "/api/v1/purchase/opening-payables/bulk", bulkimport.LandingRequest[purchasecommand.ImportOpeningPayableRow]{
		ImportID: impB, FileName: "b.xlsx", LastChunk: true, Rows: []purchasecommand.ImportOpeningPayableRow{
			{Key: "S9|BILL-1", PartyKey: "S9", BillNumber: "BILL-1", BillDate: "2026-04-10", BillAmount: "3000", OpenAmount: "2500"}}})
	wantCatalogStates(t, "payables", pay, bulkimport.StateToFix)
	row := openInboxRow(t, r.f, r.owner.AccessToken, "suppliers", "S9")
	wantLanded(t, "the retried supplier", fixAndRetry(t, r.f, r.owner.AccessToken, row, "/api/v1/purchase/suppliers/bulk/retry", "name", "Medisun Labs"))
	r.waitCreated(t, "the payable landed by the cascade", impB, 1)
}

// A held product fixed in the inbox is landed by Inventory's own retry route, and the batch waiting on
// it lands through the cascade; the log lines settle on what landed.
func TestImportInbox_RetryResubmitsToTheOwningModule(t *testing.T) {
	t.Parallel()
	r := newConformanceRig(t, conformanceOpts{})
	r.productsToBatches(t)
	if open := inboxRows(t, r.f, r.owner.AccessToken, "batches", "open"); len(open) != 0 {
		t.Fatalf("open batch rows after the cascade = %+v, want none", open)
	}
}

// The Import inbox's retry lands a customer through CRM's own route and the cascade runs on across
// modules: customers -> accounts -> receivables (CRM -> Orders), and, within a module, a product -> its
// batches and a supplier -> its payables.
func TestImportInbox_CascadeCrossesModules(t *testing.T) {
	t.Parallel()
	r := newConformanceRig(t, conformanceOpts{})
	r.customersToReceivables(t)
	r.suppliersToPayables(t)
	for _, kind := range []string{"customers", "customer_accounts", "opening_receivables", "suppliers", "opening_payables"} {
		if open := inboxRows(t, r.f, r.owner.AccessToken, kind, "open"); len(open) != 0 {
			t.Fatalf("open %s rows after the cascade = %+v, want none", kind, open)
		}
	}
}

// failInboxOnce is an inbox whose first AddMany fails as a crash between the claims and the holds would,
// the transaction rolling back; the event is delivered again.
type failInboxOnce struct {
	importsinbox.Repository
	failed atomic.Bool
}

var errInjectedCrash = errors.New("injected crash while adding held rows")

func (f *failInboxOnce) AddMany(ctx context.Context, rows ...*importsinbox.Row) (int, error) {
	if f.failed.CompareAndSwap(false, true) {
		return 0, errInjectedCrash
	}
	return f.Repository.AddMany(ctx, rows...)
}

// Every held row reaches the inbox even when the apply of its chunk event crashes once: the event is
// delivered again, the chunk applied whole, no row lost and none twice (crash window W2).
func TestImportInbox_EveryHeldRowArrives(t *testing.T) {
	t.Parallel()
	var flaky *failInboxOnce
	r := newConformanceRig(t, conformanceOpts{wrapInbox: func(in importsinbox.Repository) importsinbox.Repository {
		flaky = &failInboxOnce{Repository: in}
		return flaky
	}})
	rows := []inventorycommand.ImportProductRow{{Key: "P1", Name: "NEMOCIN 250"}}
	want := []string{"P7", "P8", "P9"}
	for _, k := range want {
		rows = append(rows, inventorycommand.ImportProductRow{Key: k, Name: ""})
	}
	got := catalogClient{f: r.f, owner: r.owner}.products(t, uuid.New(), rows...)
	wantCatalogStates(t, "products", got, bulkimport.StateIncomplete, bulkimport.StateToFix, bulkimport.StateToFix, bulkimport.StateToFix)
	for _, k := range want {
		openInboxRow(t, r.f, r.owner.AccessToken, "products", k)
	}
	if !flaky.failed.Load() {
		t.Fatal("the injected crash never happened: the proof did not exercise a redelivery")
	}
	perKey := map[string]int{}
	for _, row := range inboxRows(t, r.f, r.owner.AccessToken, "products", "open") {
		perKey[row.SourceKey]++
	}
	for _, k := range want {
		if perKey[k] != 1 {
			t.Fatalf("open rows per key = %v, want each held key once", perKey)
		}
	}
}

// A release delivered again lands nothing twice: the batch the cascade landed keeps its one opening
// movement and its stock, and the log line and the inbox row stay as they were.
func TestImportInbox_RedeliveredReleaseLandsNothingTwice(t *testing.T) {
	t.Parallel()
	r := newConformanceRig(t, conformanceOpts{})
	impB := r.productsToBatches(t)
	resolved := inboxRows(t, r.f, r.owner.AccessToken, "batches", "resolved")
	if len(resolved) != 1 || resolved[0].RecordID == "" {
		t.Fatalf("resolved batch rows = %+v, want B1 with its record", resolved)
	}
	batchID := resolved[0].RecordID
	c := catalogClient{f: r.f, owner: r.owner}
	token := r.owner.AccessToken
	b := r.f.do(t, http.MethodGet, "/api/v1/inventory/batches/"+batchID, token, nil)
	r.f.wantStatus(t, "GET batch", b, http.StatusOK)
	productID := decodeInto[struct {
		ProductID string `json:"product_id"`
	}](t, b.body).ProductID
	// the product's whole stock: its batches and its ledger, whichever batch carries them
	stockOf := func() (batches, movements int, onHand int64) {
		lb := r.f.do(t, http.MethodGet, "/api/v1/inventory/products/"+productID+"/batches", token, nil)
		r.f.wantStatus(t, "list batches", lb, http.StatusOK)
		for _, it := range decodeInto[struct {
			Items []struct {
				QuantityOnHand int64 `json:"quantity_on_hand"`
			} `json:"items"`
		}](t, lb.body).Items {
			batches++
			onHand += it.QuantityOnHand
		}
		lm := r.f.do(t, http.MethodGet, "/api/v1/inventory/products/"+productID+"/movements", token, nil)
		r.f.wantStatus(t, "list movements", lm, http.StatusOK)
		movements = len(decodeInto[struct {
			Items []json.RawMessage `json:"items"`
		}](t, lm.body).Items)
		return batches, movements, onHand
	}
	if nb, nm, stock := stockOf(); nb != 1 || nm != 1 || stock != 10 {
		t.Fatalf("before: %d batches, %d movements, %d on hand for the product, want 1, 1 and 10", nb, nm, stock)
	}
	lineOf := func() inboxLogLine {
		res := r.f.do(t, http.MethodGet, "/api/v1/imports/"+impB.String(), token, nil)
		r.f.wantStatus(t, "GET import", res, http.StatusOK)
		return decodeInto[inboxLogLine](t, res.body)
	}
	lineBefore := lineOf()
	if lineBefore.CreatedCount != 1 {
		t.Fatalf("batches line before the redelivery = %+v, want created 1", lineBefore)
	}
	releases := r.releasedOf("batches")
	if len(releases) == 0 {
		t.Fatal("no release of batch rows was seen: the cascade did not run through the event")
	}
	for range 2 {
		for _, e := range releases {
			ctx := tenancy.WithID(t.Context(), tenancy.ID(e.TenantIDClaim.String()))
			if err := r.inventory.Handle(ctx, &e); err != nil {
				t.Fatalf("redelivered release: %v", err)
			}
		}
	}
	// the outbox drains in order: once a chunk sent after the redelivery shows on its log line, every event the
	// redelivery emitted was handled before it
	marker := uuid.New()
	wantCatalogStates(t, "marker", c.products(t, marker, inventorycommand.ImportProductRow{Key: "PM", Name: "MARKER 10"}), bulkimport.StateIncomplete)
	r.waitCreated(t, "the marker chunk's log line", marker, 1)
	if nb, nm, stock := stockOf(); nb != 1 || nm != 1 || stock != 10 {
		t.Fatalf("after: %d batches, %d movements, %d on hand for the product, want 1, 1 and 10", nb, nm, stock)
	}
	after := inboxRows(t, r.f, token, "batches", "resolved")
	if len(after) != 1 || after[0].Version != resolved[0].Version || after[0].RecordID != batchID {
		t.Fatalf("batch rows after = %+v, want B1 untouched at %+v", after, resolved[0])
	}
	if got := lineOf(); got != lineBefore {
		t.Fatalf("batches line after the redelivery = %+v, want it as the cascade left it, %+v", got, lineBefore)
	}
}

// No chunk opens a second connection: the importing modules and the import log run on a pool of one
// connection, so a chunk, a retry and a cascade that asked for a second connection while holding the
// first would never return.
func TestImports_NoChunkOpensASecondConnection(t *testing.T) {
	t.Parallel()
	r := newConformanceRig(t, conformanceOpts{oneConnection: true})
	within(t, 90*time.Second, "the catalogue chunks and their cascade", r, func() { r.productsToBatches(t) })
	within(t, 90*time.Second, "the customers chunks and their cascade", r, func() { r.customersToReceivables(t) })
	within(t, 90*time.Second, "the suppliers chunks and their cascade", r, func() { r.suppliersToPayables(t) })
	if n := r.importPool.Config().MaxConns; n != 1 {
		t.Fatalf("the importing pool holds %d connections, want 1", n)
	}
}

// outcome is one concurrent commit's answer.
type outcome struct {
	status int
	state  bulkimport.State
	id     string
	body   string
	// clash is the record a to_fix answer says it clashes with.
	clash string
	err   error
}

// commitConcurrently sends n copies of one chunk at once, each under an import and a command id of its
// own, and answers each outcome; no assertion runs off the test goroutine.
func commitConcurrently(ctx context.Context, f e2eFixture, token, path string, n int, body func(imp uuid.UUID) any) []outcome {
	out := make([]outcome, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := f.tryDo(ctx, http.MethodPost, path, token, body(uuid.New()),
				map[string]string{"X-Command-Id": uuid.NewString(), "X-Forwarded-For": "198.51.100.33"})
			if err != nil {
				out[i].err = err
				return
			}
			out[i].status, out[i].body = res.status, string(res.body)
			if res.status != http.StatusOK {
				out[i].state = bulkimport.State(strings.TrimSpace(string(res.body)))
				return
			}
			var ans landedAnswer
			if err := json.Unmarshal(res.body, &ans); err != nil || len(ans.Results) != 1 {
				out[i].err = errors.New("a commit of one row answered " + string(res.body))
				return
			}
			out[i].state, out[i].id = ans.Results[0].State, ans.Results[0].ID
			for _, rs := range ans.Results[0].Reasons {
				if rs.Code == "clashes_with" {
					out[i].clash = rs.RecordID
				}
			}
		}()
	}
	wg.Wait()
	return out
}

// wantLandedOnce asserts that of the concurrent commits of one key exactly one created the record, the
// others answered already_there with its id or 409 import_conflict (the loser met the winner mid-chunk),
// and a later commit answers already_there with that same record.
func wantLandedOnce(t *testing.T, got []outcome, again func() bulkimport.Landed) {
	t.Helper()
	var created, there, conflict, clash int
	var id string
	for _, o := range got {
		switch {
		case o.err != nil:
			t.Fatalf("a commit failed: %v", o.err)
		case o.status == http.StatusOK && o.state == bulkimport.StateCreated:
			created++
			id = o.id
		case o.status == http.StatusOK && o.state == bulkimport.StateAlreadyThere:
			there++
		case o.status == http.StatusOK && o.state == bulkimport.StateToFix && o.clash != "":
			clash++ // the winner's record was visible: the loser is told what it clashes with
		case o.status == http.StatusConflict && strings.Contains(string(o.state), "import_conflict"):
			conflict++
		default:
			t.Fatalf("a commit answered %d %q: %s", o.status, o.state, o.body)
		}
	}
	if created != 1 || created+there+conflict+clash != len(got) {
		t.Fatalf("outcomes %+v: want exactly one created, the rest already_there, clashing with the record or import_conflict", got)
	}
	for _, o := range got {
		if o.clash != "" && o.clash != id {
			t.Fatalf("a commit clashed with %s, want the created record %s", o.clash, id)
		}
	}
	if l := again(); l.State != bulkimport.StateAlreadyThere || l.ID != id {
		t.Fatalf("a later commit = %+v, want already_there with record %s", l, id)
	}
}

// Concurrent commits of one supplier key land it once.
func TestImports_ConcurrentCommitsOfOneKeyLandOnce(t *testing.T) {
	t.Parallel()
	t.Run("suppliers", func(t *testing.T) { // arch-test:serial — each starts its own Postgres and log router
		r := newConformanceRig(t, conformanceOpts{})
		row := purchasecommand.ImportSupplierRow{Key: "S1", Name: "Medisun Labs", State: "27", DrugLicence: bulkDrugLicence}
		body := func(imp uuid.UUID) any {
			return bulkimport.LandingRequest[purchasecommand.ImportSupplierRow]{ImportID: imp, FileName: "s.xlsx", LastChunk: true, Rows: []purchasecommand.ImportSupplierRow{row}}
		}
		wantLandedOnce(t, commitConcurrently(t.Context(), r.f, r.owner.AccessToken, suppliersBulkURL, 2, body), func() bulkimport.Landed {
			return r.post(t, suppliersBulkURL, body(uuid.New()))[0]
		})
	})
	t.Run("opening_payables", func(t *testing.T) { // arch-test:serial — each starts its own Postgres and log router
		r := newConformanceRig(t, conformanceOpts{})
		const path = "/api/v1/purchase/opening-payables/bulk"
		sup := r.post(t, suppliersBulkURL, bulkimport.LandingRequest[purchasecommand.ImportSupplierRow]{
			ImportID: uuid.New(), FileName: "s.xlsx", LastChunk: true, Rows: []purchasecommand.ImportSupplierRow{
				{Key: "S1", Name: "Medisun Labs", State: "27", DrugLicence: bulkDrugLicence}}})
		wantCatalogStates(t, "supplier", sup, bulkimport.StateCreated)
		row := purchasecommand.ImportOpeningPayableRow{Key: "S1|BILL-1", PartyKey: "S1", BillNumber: "BILL-1", BillDate: "2026-04-10", BillAmount: "3000", OpenAmount: "2500"}
		body := func(imp uuid.UUID) any {
			return bulkimport.LandingRequest[purchasecommand.ImportOpeningPayableRow]{ImportID: imp, FileName: "b.xlsx", LastChunk: true, Rows: []purchasecommand.ImportOpeningPayableRow{row}}
		}
		got := commitConcurrently(t.Context(), r.f, r.owner.AccessToken, path, 3, body)
		wantLandedOnce(t, got, func() bulkimport.Landed {
			return r.post(t, path, body(uuid.New()))[0]
		})
		// a loser that was told it clashes was held; the winner's claim resolves that row whichever came first
		var clashes int
		for _, o := range got {
			if o.clash != "" {
				clashes++
			}
		}
		waitFor(t, "no open payable row is left", func() bool {
			return len(inboxRows(t, r.f, r.owner.AccessToken, "opening_payables", "open")) == 0 &&
				len(inboxRows(t, r.f, r.owner.AccessToken, "opening_payables", "resolved")) >= clashes
		})
	})
}

// The watchdog releases a step that waits for a connection: with the importing pool's only connection held
// by the test, a chunk's request blocks, and the step fails within the bound instead of hanging.
func TestWithin_ReleasesAStepBlockedOnTheConnection(t *testing.T) {
	t.Parallel()
	r := newConformanceRig(t, conformanceOpts{oneConnection: true})
	held, err := r.importPool.Acquire(t.Context())
	if err != nil {
		t.Fatalf("hold the connection: %v", err)
	}
	defer held.Release()
	var reqErr error
	var resp httpResp
	start := time.Now()
	timedOut := boundedStep(3*time.Second, r, func() {
		resp, reqErr = r.f.tryDo(t.Context(), http.MethodPost, "/api/v1/inventory/products/bulk", r.owner.AccessToken,
			bulkimport.LandingRequest[inventorycommand.ImportProductRow]{ImportID: uuid.New(), FileName: "p.xlsx", LastChunk: true,
				Rows: []inventorycommand.ImportProductRow{{Key: "P1", Name: "NEMOCIN 250"}}},
			map[string]string{"X-Command-Id": uuid.NewString(), "X-Forwarded-For": "198.51.100.34"})
	})
	if !timedOut || reqErr == nil {
		t.Fatalf("timedOut = %v, request error = %v, answer %d %s: want the blocked request cancelled by the watchdog", timedOut, reqErr, resp.status, resp.body)
	}
	if took := time.Since(start); took > 20*time.Second {
		t.Fatalf("the blocked step took %s to fail, want about the 3s bound", took)
	}
}
