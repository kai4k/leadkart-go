//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); the log's router and forwarder
// stop with the test (runImportLog).
//
// arch-test:no-synctest — HTTP round trips, Postgres and the outbox on the real clock.

package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	crmapp "github.com/leadkart/leadkart-go/internal/crm/app"
	crmcommand "github.com/leadkart/leadkart-go/internal/crm/app/command"
	crmsubscribers "github.com/leadkart/leadkart-go/internal/crm/ports/subscribers"
	importsports "github.com/leadkart/leadkart-go/internal/imports/ports"
	inventorycommand "github.com/leadkart/leadkart-go/internal/inventory/app/command"
	inventorysubscribers "github.com/leadkart/leadkart-go/internal/inventory/ports/subscribers"
	ordersapp "github.com/leadkart/leadkart-go/internal/orders/app"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
	orderssubscribers "github.com/leadkart/leadkart-go/internal/orders/ports/subscribers"
	purchasecommand "github.com/leadkart/leadkart-go/internal/purchase/app/command"
)

// The Import inbox follows the kinds' chunk events and holds no key of its own (design 2026-12-12
// §4.2.3): a held row is landed again by its owning module's own POST …/bulk/retry, and what that lands
// releases the rows waiting on it through imports.held_rows_released.v1, each module retrying its own.
// These tests run that path whole: the module routes, the outbox, the import log and the cascade.

// newConformanceWorld serves every per-row kind and the Import inbox, and runs the import log and the
// kinds' held-rows-released subscribers on the outbox, as the API and worker run them.
func newConformanceWorld(t *testing.T) (e2eFixture, registeredTenant) {
	t.Helper()
	var crm crmapp.Application
	var orders ordersapp.Application
	var apps importingApps
	fx, _ := newE2EChainFixtureOf(t, nil, func(pool *pgxpool.Pool, _ identityWiring) (crmapp.Application, ordersapp.Application, []serverOption) {
		deps := depsOf(pool, time.Now)
		apps = wireImporting(deps)
		crm, orders = wireCrm(deps), apps.Orders
		return crm, orders, []serverOption{withPurchase(apps.Purchase), withImports(apps.Imports)}
	})
	cascade := [][]cqrs.EventHandler{
		inventorysubscribers.Handlers(nil, nil, nil, inventorysubscribers.NewHeldRowsReleasedSubscriber(apps.Inventory.Commands.ImportProducts, apps.Inventory.Commands.ImportBatches, silentLogger())),
		crmsubscribers.HeldRowsReleasedHandlers(crmsubscribers.NewHeldRowsReleasedSubscriber(*crm.Commands.ImportCustomers, silentLogger())),
		orderssubscribers.Handlers(nil, nil, nil, nil, nil, orderssubscribers.NewHeldRowsReleasedSubscriber(orders.Commands.ImportCustomerAccounts, orders.Commands.ImportOpeningReceivables, silentLogger())),
	}
	var also []cqrs.EventHandler
	for _, h := range cascade {
		also = append(also, h...)
	}
	runImportLog(t, fx, also...)
	return fx, fx.registerAndLogin(t, "conf")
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

// A held product fixed in the inbox is landed by Inventory's own retry route, and the batch waiting on
// it lands through the cascade; the log lines settle on what landed.
func TestImportInbox_RetryResubmitsToTheOwningModule(t *testing.T) {
	f, owner := newConformanceWorld(t)
	c := catalogClient{f: f, owner: owner}
	token := owner.AccessToken
	impP, impB := uuid.New(), uuid.New()

	wantCatalogStates(t, "products", c.products(t, impP,
		inventorycommand.ImportProductRow{Key: "P1", Name: "NEMOCIN 250"},
		inventorycommand.ImportProductRow{Key: "P9", Name: ""}), bulkimport.StateIncomplete, bulkimport.StateToFix)
	wantCatalogStates(t, "batches", c.batches(t, impB,
		inventorycommand.ImportBatchRow{Key: "B1", ProductKey: "P9", BatchNumber: "NB1", Expiry: "2099-03"}), bulkimport.StateToFix)

	row := openInboxRow(t, f, token, "products", "P9")
	got := fixAndRetry(t, f, token, row, "/api/v1/inventory/products/bulk/retry", "name", "NEMOCIN 500")
	if got.State != bulkimport.StateCreated && got.State != bulkimport.StateIncomplete {
		t.Fatalf("the retried product = %+v, want it landed", got)
	}
	waitFor(t, "the batch landed by the cascade", func() bool {
		r := f.do(t, http.MethodGet, "/api/v1/imports/"+impB.String(), token, nil)
		return r.status == http.StatusOK && decodeInto[inboxLogLine](t, r.body).CreatedCount == 1
	})
}

// The Import inbox's retry lands a customer through CRM's own route, and the cascade runs on: the
// customer's account (Orders) lands, then the bill waiting on the account (customers -> accounts ->
// receivables).
func TestImportInbox_CascadeCrossesModules(t *testing.T) {
	f, owner := newConformanceWorld(t)
	token := owner.AccessToken
	impC, impA, impR := uuid.New(), uuid.New(), uuid.New()
	post := func(path string, body any) {
		t.Helper()
		r := f.doWithHeaders(t, http.MethodPost, path, token, body, map[string]string{"X-Command-Id": uuid.NewString(), "X-Forwarded-For": "198.51.100.32"})
		f.wantStatus(t, path, r, http.StatusOK)
	}
	post("/api/v1/crm/customers/bulk", bulkimport.LandingRequest[crmcommand.ImportCustomerRow]{
		ImportID: impC, FileName: "c.xlsx", LastChunk: true, Rows: []crmcommand.ImportCustomerRow{{Key: "C1", Name: ""}}})
	post("/api/v1/orders/customer-accounts/bulk", bulkimport.LandingRequest[orderscommand.ImportCustomerAccountRow]{
		ImportID: impA, FileName: "c.xlsx", LastChunk: true, Rows: []orderscommand.ImportCustomerAccountRow{{Key: "C1", CreditLimit: "50000", TermsDays: "30"}}})
	post("/api/v1/orders/opening-receivables/bulk", bulkimport.LandingRequest[orderscommand.ImportOpeningReceivableRow]{
		ImportID: impR, FileName: "c.xlsx", LastChunk: true, Rows: []orderscommand.ImportOpeningReceivableRow{
			{Key: "C1|INV-1", PartyKey: "C1", BillNumber: "INV-1", BillDate: "2026-04-10", BillAmount: "3000", OpenAmount: "2500"}}})

	row := openInboxRow(t, f, token, "customers", "C1")
	got := fixAndRetry(t, f, token, row, "/api/v1/crm/customers/bulk/retry", "name", "Sharma Medicals")
	if got.State != bulkimport.StateCreated && got.State != bulkimport.StateIncomplete {
		t.Fatalf("the retried customer = %+v, want it landed", got)
	}
	for _, line := range []struct {
		what string
		imp  uuid.UUID
	}{{"the account", impA}, {"the bill", impR}} {
		waitFor(t, line.what+" landed by the cascade", func() bool {
			r := f.do(t, http.MethodGet, "/api/v1/imports/"+line.imp.String(), token, nil)
			return r.status == http.StatusOK && decodeInto[inboxLogLine](t, r.body).CreatedCount == 1
		})
	}
}

// Two imports committing one supplier key at once land it once: the module's own unique key decides;
// the other answers already_there, or 409 import_conflict when it lost the race mid-chunk (never a
// second supplier, never a 5xx).
func TestImports_ConcurrentCommitsOfOneKeyLandOnce(t *testing.T) {
	f, owner := newConformanceWorld(t)
	row := purchasecommand.ImportSupplierRow{Key: "S1", Name: "Medisun Labs", State: "27", DrugLicence: bulkDrugLicence}
	states := make(chan bulkimport.State, 2)
	for range 2 {
		go func() {
			r := f.doWithHeaders(t, http.MethodPost, suppliersBulkURL, owner.AccessToken, bulkimport.LandingRequest[purchasecommand.ImportSupplierRow]{
				ImportID: uuid.New(), FileName: "s.xlsx", LastChunk: true, Rows: []purchasecommand.ImportSupplierRow{row}},
				map[string]string{"X-Command-Id": uuid.NewString(), "X-Forwarded-For": "198.51.100.33"})
			switch {
			case r.status == http.StatusOK:
				states <- decodeInto[landedAnswer](t, r.body).Results[0].State
			case r.status == http.StatusConflict && strings.Contains(string(r.body), "import_conflict"):
				states <- bulkimport.StateAlreadyThere
			default:
				t.Errorf("commit = %d: %s", r.status, r.body)
				states <- ""
			}
		}()
	}
	got := map[bulkimport.State]int{}
	for range 2 {
		got[<-states]++
	}
	if got[bulkimport.StateCreated] != 1 || got[bulkimport.StateAlreadyThere] != 1 {
		t.Fatalf("states = %v, want one created and one already_there", got)
	}
	r := f.do(t, http.MethodGet, "/api/v1/purchase/suppliers?page_size=100", owner.AccessToken, nil)
	f.wantStatus(t, "list suppliers", r, http.StatusOK)
	if items := decodeInto[struct {
		Items []json.RawMessage `json:"items"`
	}](t, r.body).Items; len(items) != 1 {
		t.Fatalf("suppliers = %d, want 1", len(items))
	}
}
