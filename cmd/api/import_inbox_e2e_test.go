//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); the log's router and forwarder
// stop with the test (runImportLog).
//
// arch-test:no-synctest — HTTP round trips, Postgres and the outbox on the real clock.

package main

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/cmd/internal/bridges"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	crmapp "github.com/leadkart/leadkart-go/internal/crm/app"
	importsports "github.com/leadkart/leadkart-go/internal/imports/ports"
	inventorycommand "github.com/leadkart/leadkart-go/internal/inventory/app/command"
	ordersapp "github.com/leadkart/leadkart-go/internal/orders/app"
)

// The Import inbox (workbook importer plan 2026-12-09, Task 11) through the real public chain,
// Postgres and the outbox: GET /api/v1/imports/inbox, GET /api/v1/imports/inbox/{rowId} and
// POST /api/v1/imports/inbox/{rowId}/retry, wired as cmd/api wires them (withInboxRetry).

// newInboxWorld is a chain fixture serving the per-row kinds and the imports module with its retry,
// every kind's handler over the one ledger, as main builds them.
func newInboxWorld(t *testing.T) (e2eFixture, registeredTenant) {
	t.Helper()
	fx, _ := newE2EChainFixtureOf(t, nil, func(pool *pgxpool.Pool, w identityWiring) (crmapp.Application, ordersapp.Application, []serverOption) {
		imports := buildImportsApp(pool, time.Now)
		deps := importDeps{Ledger: importLedger(imports), Budget: w.BulkImport}
		orders := buildOrdersApp(pool, time.Now, deps)
		inventory := buildInventoryApp(pool, nil, deps)
		purchase := buildPurchaseApp(pool, time.Now, deps)
		imports = withInboxRetry(pool, time.Now, imports, bridges.ImportHandlers{
			Suppliers:        purchase.Commands.ImportSuppliers,
			Products:         inventory.Commands.ImportProducts,
			Batches:          inventory.Commands.ImportBatches,
			CustomerAccounts: orders.Commands.ImportCustomerAccounts,
			OpeningBills:     orders.Commands.ImportOpeningBills,
		})
		return crmapp.Application{}, orders, []serverOption{withPurchase(purchase), withImports(imports)}
	})
	return fx, fx.registerAndLogin(t, "inbox")
}

type inboxLogLine struct {
	CreatedCount int    `json:"created_count"`
	FailedCount  int    `json:"failed_count"`
	Status       string `json:"status"`
}

// waitForLine waits until the import's log line reads want.
func waitForLine(t *testing.T, f e2eFixture, token string, importID uuid.UUID, what string, want inboxLogLine) {
	t.Helper()
	var line inboxLogLine
	waitFor(t, what, func() bool {
		r := f.do(t, http.MethodGet, "/api/v1/imports/"+importID.String(), token, nil)
		if r.status != http.StatusOK {
			return false
		}
		line = decodeInto[inboxLogLine](t, r.body)
		return line == want
	})
}

// A retry that lands a product moves its log line (failed −1, created +1) and lands the batch that
// waited for it, whose own line moves the same way; each line takes one retry chunk and keeps its
// status.
func TestE2E_Inbox_RetryUpdatesTheLog(t *testing.T) {
	f, owner := newInboxWorld(t)
	runImportLog(t, f)
	c := catalogClient{f: f, owner: owner}
	token := owner.AccessToken
	impP, impB := uuid.New(), uuid.New()

	wantCatalogStates(t, "products", c.products(t, impP,
		inventorycommand.ImportProductRow{Key: "P1", Name: "NEMOCIN 250"},
		inventorycommand.ImportProductRow{Key: "P9", Name: ""}), bulkimport.StateIncomplete, bulkimport.StateToFix)
	wantCatalogStates(t, "batches", c.batches(t, impB,
		inventorycommand.ImportBatchRow{Key: "B0", ProductKey: "P1", BatchNumber: "NB0", Expiry: "2099-03"},
		inventorycommand.ImportBatchRow{Key: "B1", ProductKey: "P9", BatchNumber: "NB1", Expiry: "2099-03"}), bulkimport.StateIncomplete, bulkimport.StateToFix)
	waitForLine(t, f, token, impP, "the products line", inboxLogLine{CreatedCount: 1, FailedCount: 1, Status: "done"})
	waitForLine(t, f, token, impB, "the batches line", inboxLogLine{CreatedCount: 1, FailedCount: 1, Status: "done"})

	r := f.do(t, http.MethodGet, "/api/v1/imports/inbox?kind=products&import_id="+impP.String(), token, nil)
	f.wantStatus(t, "list the inbox", r, http.StatusOK)
	page := decodeInto[importsports.ListInboxResponse](t, r.body)
	if len(page.Items) != 1 || page.Items[0].SourceKey != "P9" || page.Items[0].Status != "open" {
		t.Fatalf("inbox = %+v, want the open P9", page.Items)
	}
	p9 := page.Items[0]
	r = f.do(t, http.MethodGet, "/api/v1/imports/inbox/"+p9.ID, token, nil)
	f.wantStatus(t, "read P9", r, http.StatusOK)
	if row := decodeInto[importsports.InboxRowDto](t, r.body); len(row.WaitingChildren) != 1 || row.WaitingChildren[0].SourceKey != "B1" {
		t.Fatalf("P9 children = %+v, want B1 waiting", row.WaitingChildren)
	}

	var payload map[string]any
	if err := json.Unmarshal(p9.Payload, &payload); err != nil {
		t.Fatalf("P9 payload: %v", err)
	}
	payload["name"] = "NEMOCIN 500"
	r = c.send(t, "/api/v1/imports/inbox/"+p9.ID+"/retry", token, uuid.NewString(), map[string]any{"version": p9.Version, "payload": payload})
	f.wantStatus(t, "retry P9", r, http.StatusOK)
	row := decodeInto[importsports.InboxRowDto](t, r.body)
	if row.Status != "resolved" || row.ResolvedState != "incomplete" || row.RecordID == "" ||
		len(row.WaitingChildren) != 1 || row.WaitingChildren[0].Status != "resolved" {
		t.Fatalf("retried P9 = %+v", row)
	}

	waitForLine(t, f, token, impP, "the products line after the retry", inboxLogLine{CreatedCount: 2, FailedCount: 0, Status: "done"})
	waitForLine(t, f, token, impB, "the batches line after the retry", inboxLogLine{CreatedCount: 2, FailedCount: 0, Status: "done"})
	r = f.do(t, http.MethodGet, "/api/v1/imports/inbox?import_id="+impB.String(), token, nil)
	f.wantStatus(t, "list the batches' open rows", r, http.StatusOK)
	if left := decodeInto[importsports.ListInboxResponse](t, r.body).Items; len(left) != 0 {
		t.Fatalf("open rows of the batches import = %+v, want none", left)
	}
}
