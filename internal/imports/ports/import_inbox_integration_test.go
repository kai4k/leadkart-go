//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); the log's router and forwarder
// stop with the test (runImportLog).
//
// arch-test:no-synctest — HTTP round trips, Postgres and the outbox on the real clock.

package ports_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	crmapp "github.com/leadkart/leadkart-go/internal/crm/app"
	"github.com/leadkart/leadkart-go/internal/host"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	importsports "github.com/leadkart/leadkart-go/internal/imports/ports"
	inventorycommand "github.com/leadkart/leadkart-go/internal/inventory/app/command"
	ordersapp "github.com/leadkart/leadkart-go/internal/orders/app"
)

// The Import inbox (workbook importer plan 2026-12-09, Task 11) through the real public chain,
// Postgres and the outbox: GET /api/v1/imports/inbox, GET /api/v1/imports/inbox/{rowId} and
// PATCH /api/v1/imports/inbox/{rowId}, wired as cmd/api wires them.

// newInboxWorld is a chain fixture serving the per-row kinds (each with its own retry route) and the imports
// module, as main builds them (wireImporting).
func newInboxWorld(t *testing.T) (hosttest.HTTPFixture, hosttest.RegisteredTenant) {
	t.Helper()
	fx, _ := hosttest.NewHTTPChainFixtureOf(t, nil, func(pool *pgxpool.Pool, _ host.IdentityWiring) (crmapp.Application, ordersapp.Application, []host.ServerOption) {
		apps := host.WireImporting(hosttest.DepsOf(pool, time.Now))
		return crmapp.Application{}, apps.Orders, []host.ServerOption{host.WithPurchase(apps.Purchase), host.WithImports(apps.Imports)}
	})
	return fx, fx.RegisterAndLogin(t, "inbox")
}

// An edit of a held product changes its payload and nothing else: the row stays open with its batch
// waiting and no log line moves (retrying lands the rows, from the kinds' own modules).
func TestHTTP_Inbox_EditKeepsTheRowOpenAndMovesNoLine(t *testing.T) {
	t.Parallel()
	f, owner := newInboxWorld(t)
	hosttest.RunImportLog(t, f)
	c := hosttest.CatalogClient{F: f, Owner: owner}
	token := owner.AccessToken
	impP, impB := uuid.New(), uuid.New()

	hosttest.WantCatalogStates(t, "products", c.Products(t, impP,
		inventorycommand.ImportProductRow{Key: "P1", Name: "NEMOCIN 250"},
		inventorycommand.ImportProductRow{Key: "P9", Name: ""}), bulkimport.StateIncomplete, bulkimport.StateToFix)
	hosttest.WantCatalogStates(t, "batches", c.Batches(t, impB,
		inventorycommand.ImportBatchRow{Key: "B0", ProductKey: "P1", BatchNumber: "NB0", Expiry: "2099-03"},
		inventorycommand.ImportBatchRow{Key: "B1", ProductKey: "P9", BatchNumber: "NB1", Expiry: "2099-03"}), bulkimport.StateIncomplete, bulkimport.StateToFix)
	hosttest.WaitForLine(t, f, token, impP, "the products line", hosttest.InboxLogLine{CreatedCount: 1, FailedCount: 1, Status: "done"})
	hosttest.WaitForLine(t, f, token, impB, "the batches line", hosttest.InboxLogLine{CreatedCount: 1, FailedCount: 1, Status: "done"})

	r := f.Do(t, http.MethodGet, "/api/v1/imports/inbox?kind=products&import_id="+impP.String(), token, nil)
	f.WantStatus(t, "list the inbox", r, http.StatusOK)
	page := hosttest.DecodeInto[importsports.ListInboxResponse](t, r.Body)
	if len(page.Items) != 1 || page.Items[0].SourceKey != "P9" || page.Items[0].Status != "open" {
		t.Fatalf("inbox = %+v, want the open P9", page.Items)
	}
	p9 := page.Items[0]
	r = f.Do(t, http.MethodGet, "/api/v1/imports/inbox/"+p9.ID, token, nil)
	f.WantStatus(t, "read P9", r, http.StatusOK)
	if row := hosttest.DecodeInto[importsports.InboxRowDto](t, r.Body); len(row.WaitingChildren) != 1 || row.WaitingChildren[0].SourceKey != "B1" {
		t.Fatalf("P9 children = %+v, want B1 waiting", row.WaitingChildren)
	}

	var payload map[string]any
	if err := json.Unmarshal(p9.Payload, &payload); err != nil {
		t.Fatalf("P9 payload: %v", err)
	}
	payload["name"] = "NEMOCIN 500"
	r = f.DoWithHeaders(t, http.MethodPatch, "/api/v1/imports/inbox/"+p9.ID, token, map[string]any{"version": p9.Version, "payload": payload},
		map[string]string{"X-Command-Id": uuid.NewString(), "X-Forwarded-For": "198.51.100.11"})
	f.WantStatus(t, "edit P9", r, http.StatusOK)
	row := hosttest.DecodeInto[importsports.InboxRowDto](t, r.Body)
	if row.Status != "open" || row.Version != p9.Version+1 || len(row.WaitingChildren) != 1 || row.WaitingChildren[0].Status != "open" ||
		!strings.Contains(string(row.Payload), "NEMOCIN 500") {
		t.Fatalf("edited P9 = %+v, want it open at the next version with its new payload and B1 still waiting", row)
	}
	// an edit lands nothing: both lines keep their counts (the products module's retry moves them)
	hosttest.WaitForLine(t, f, token, impP, "the products line after the edit", hosttest.InboxLogLine{CreatedCount: 1, FailedCount: 1, Status: "done"})
	hosttest.WaitForLine(t, f, token, impB, "the batches line after the edit", hosttest.InboxLogLine{CreatedCount: 1, FailedCount: 1, Status: "done"})
}

// Another company's inbox row does not exist for the caller: its read, edit and dismissal are 404
// inbox_row_not_found, and listing by the other company's import finds nothing (Task 11 review M6).
func TestHTTP_Inbox_AnotherCompanysRowIsNotFound(t *testing.T) {
	t.Parallel()
	f, owner := newInboxWorld(t)
	other := f.RegisterAndLogin(t, "inboxother")
	c := hosttest.CatalogClient{F: f, Owner: owner}
	imp := uuid.New()
	hosttest.WantCatalogStates(t, "products", c.Products(t, imp, inventorycommand.ImportProductRow{Key: "P9", Name: ""}), bulkimport.StateToFix)
	// the row reaches the inbox through the import log's subscriber: run it, and wait for the row
	hosttest.RunImportLog(t, f)
	var r hosttest.HttpResp
	hosttest.WaitFor(t, "the owner's held row", func() bool {
		r = f.Do(t, http.MethodGet, "/api/v1/imports/inbox?import_id="+imp.String(), owner.AccessToken, nil)
		return r.Status == http.StatusOK && len(hosttest.DecodeInto[importsports.ListInboxResponse](t, r.Body).Items) == 1
	})
	f.WantStatus(t, "the owner lists the inbox", r, http.StatusOK)
	page := hosttest.DecodeInto[importsports.ListInboxResponse](t, r.Body)
	if len(page.Items) != 1 {
		t.Fatalf("the owner's inbox = %+v, want P9", page.Items)
	}
	row := page.Items[0]

	r = f.Do(t, http.MethodGet, "/api/v1/imports/inbox?import_id="+imp.String(), other.AccessToken, nil)
	f.WantStatus(t, "the other company lists by the import", r, http.StatusOK)
	if got := hosttest.DecodeInto[importsports.ListInboxResponse](t, r.Body); len(got.Items) != 0 || got.HasMore {
		t.Fatalf("the other company's page = %+v, want empty", got)
	}
	for _, step := range []struct {
		what string
		r    hosttest.HttpResp
	}{
		{"read", f.Do(t, http.MethodGet, "/api/v1/imports/inbox/"+row.ID, other.AccessToken, nil)},
		{"edit", f.DoWithHeaders(t, http.MethodPatch, "/api/v1/imports/inbox/"+row.ID, other.AccessToken,
			map[string]any{"version": row.Version, "payload": map[string]string{"source_key": "P9"}},
			map[string]string{"X-Command-Id": uuid.NewString(), "X-Forwarded-For": "198.51.100.11"})},
		{"dismiss", c.Send(t, "/api/v1/imports/inbox/"+row.ID+"/dismiss", other.AccessToken, uuid.NewString(),
			map[string]any{"version": row.Version, "reason": "Not ours"})},
	} {
		f.WantStatus(t, "the other company's "+step.what, step.r, http.StatusNotFound)
		if code := hosttest.DecodeInto[struct {
			Error string `json:"error"`
		}](t, step.r.Body).Error; code != importsports.ErrCodeInboxRowNotFound {
			t.Fatalf("the other company's %s = %s, want %s", step.what, step.r.Body, importsports.ErrCodeInboxRowNotFound)
		}
	}
	r = f.Do(t, http.MethodGet, "/api/v1/imports/inbox/"+row.ID, owner.AccessToken, nil)
	f.WantStatus(t, "the owner reads P9 after", r, http.StatusOK)
	if got := hosttest.DecodeInto[importsports.InboxRowDto](t, r.Body); got.Status != "open" || got.Version != row.Version {
		t.Fatalf("P9 after the other company's writes = %+v, want it untouched", got)
	}
}
