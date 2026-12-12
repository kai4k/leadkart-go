//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); the log's router and forwarder
// stop with the test (runImportLog).
//
// arch-test:no-synctest — HTTP round trips, Postgres and the outbox on the real clock.

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/cmd/internal/bridges"
	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	crmapp "github.com/leadkart/leadkart-go/internal/crm/app"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	importscommand "github.com/leadkart/leadkart-go/internal/imports/app/command"
	importsports "github.com/leadkart/leadkart-go/internal/imports/ports"
	inventorycommand "github.com/leadkart/leadkart-go/internal/inventory/app/command"
	ordersapp "github.com/leadkart/leadkart-go/internal/orders/app"
)

// The Import inbox (workbook importer plan 2026-12-09, Task 11) through the real public chain,
// Postgres and the outbox: GET /api/v1/imports/inbox, GET /api/v1/imports/inbox/{rowId} and
// PATCH /api/v1/imports/inbox/{rowId}, wired as cmd/api wires them.

// newInboxWorld is a chain fixture serving the per-row kinds and the imports module with its retry,
// every kind's handler over the one ledger, as main builds them (wireImporting).
func newInboxWorld(t *testing.T) (e2eFixture, registeredTenant) {
	t.Helper()
	fx, _ := newE2EChainFixtureOf(t, nil, func(pool *pgxpool.Pool, _ identityWiring) (crmapp.Application, ordersapp.Application, []serverOption) {
		apps := wireImporting(depsOf(pool, time.Now))
		return crmapp.Application{}, apps.Orders, []serverOption{withPurchase(apps.Purchase), withImports(apps.Imports)}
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

// An edit of a held product changes its payload and nothing else: the row stays open with its batch
// waiting and no log line moves (retrying lands the rows, from the kinds' own modules).
func TestE2E_Inbox_EditKeepsTheRowOpenAndMovesNoLine(t *testing.T) {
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
	r = f.doWithHeaders(t, http.MethodPatch, "/api/v1/imports/inbox/"+p9.ID, token, map[string]any{"version": p9.Version, "payload": payload},
		map[string]string{"X-Command-Id": uuid.NewString(), "X-Forwarded-For": "198.51.100.11"})
	f.wantStatus(t, "edit P9", r, http.StatusOK)
	row := decodeInto[importsports.InboxRowDto](t, r.body)
	if row.Status != "open" || row.Version != p9.Version+1 || len(row.WaitingChildren) != 1 || row.WaitingChildren[0].Status != "open" ||
		!strings.Contains(string(row.Payload), "NEMOCIN 500") {
		t.Fatalf("edited P9 = %+v, want it open at the next version with its new payload and B1 still waiting", row)
	}
	// an edit lands nothing: both lines keep their counts (the products module's retry moves them)
	waitForLine(t, f, token, impP, "the products line after the edit", inboxLogLine{CreatedCount: 1, FailedCount: 1, Status: "done"})
	waitForLine(t, f, token, impB, "the batches line after the edit", inboxLogLine{CreatedCount: 1, FailedCount: 1, Status: "done"})
}

// Every per-row kind's real handler, in its retry mode through the inbox's landers, answers a key its
// own import claimed already_there, with the record: a retry tells a repeat by no import
// (bulkimport.TriageImport), so a second retry of a landed row is never duplicate_in_workbook (Task 11
// review M6). Each kind lands its row once (the claim), then again under the same import, in order (the
// batch's product lands before it).
func TestE2E_Inbox_ARetryOfAKeyItsImportClaimedIsAlreadyThere(t *testing.T) {
	f, owner := newInboxWorld(t)
	tid := tenant.ID(owner.TenantID)
	actor := bulkimport.Actor{MembershipID: uuid.MustParse(owner.MembershipID)}
	landers := bridges.ImportLanders(wireImporting(depsOf(f.Pool, time.Now)).handlers())
	tx := pg.NewTransactor(f.Pool)
	for _, c := range []struct {
		kind bulkimport.Kind
		row  string
	}{
		{bulkimport.KindSuppliers, `{"source_key":"S1","name":"Fixed Co","kind":"Packing","state":"27"}`},
		// The catalogue kinds (products, batches) and the Orders kinds (customer_accounts, opening_receivables)
		// are retried by their own modules, through /inventory/{products,batches}/bulk/retry and
		// /orders/*/bulk/retry: their module-route e2e is restored by X3.
	} {
		// arch-test:serial — the kinds land in order on one company: a batch needs its product landed, a bill its customer.
		t.Run(string(c.kind), func(t *testing.T) {
			importID := uuid.New()
			land := func(what string) bulkimport.Landed {
				t.Helper()
				var out []bulkimport.Landed
				err := tx.WithinTenantTx(t.Context(), tid.String(), func(ctx context.Context) error {
					var err error
					out, err = landers[c.kind].Land(ctx, importscommand.LandRows{TenantID: tid, Actor: actor, Kind: c.kind,
						ImportID: importID, FileName: "nemo.xlsx", Payloads: []json.RawMessage{json.RawMessage(c.row)}})
					return err
				})
				if err != nil || len(out) != 1 {
					t.Fatalf("%s %s: %v, %+v", c.kind, what, err, out)
				}
				return out[0]
			}
			first := land("first retry")
			if first.State != bulkimport.StateCreated && first.State != bulkimport.StateIncomplete {
				t.Fatalf("%s: the first retry = %+v, want it landed", c.kind, first)
			}
			if again := land("second retry"); again.State != bulkimport.StateAlreadyThere || again.ID != first.ID {
				t.Fatalf("%s: the second retry = %+v, want already_there %s", c.kind, again, first.ID)
			}
		})
	}
}

// Another company's inbox row does not exist for the caller: its read, edit and dismissal are 404
// inbox_row_not_found, and listing by the other company's import finds nothing (Task 11 review M6).
func TestE2E_Inbox_AnotherCompanysRowIsNotFound(t *testing.T) {
	f, owner := newInboxWorld(t)
	other := f.registerAndLogin(t, "inboxother")
	c := catalogClient{f: f, owner: owner}
	imp := uuid.New()
	wantCatalogStates(t, "products", c.products(t, imp, inventorycommand.ImportProductRow{Key: "P9", Name: ""}), bulkimport.StateToFix)
	// the row reaches the inbox through the import log's subscriber: run it, and wait for the row
	runImportLog(t, f)
	var r httpResp
	waitFor(t, "the owner's held row", func() bool {
		r = f.do(t, http.MethodGet, "/api/v1/imports/inbox?import_id="+imp.String(), owner.AccessToken, nil)
		return r.status == http.StatusOK && len(decodeInto[importsports.ListInboxResponse](t, r.body).Items) == 1
	})
	f.wantStatus(t, "the owner lists the inbox", r, http.StatusOK)
	page := decodeInto[importsports.ListInboxResponse](t, r.body)
	if len(page.Items) != 1 {
		t.Fatalf("the owner's inbox = %+v, want P9", page.Items)
	}
	row := page.Items[0]

	r = f.do(t, http.MethodGet, "/api/v1/imports/inbox?import_id="+imp.String(), other.AccessToken, nil)
	f.wantStatus(t, "the other company lists by the import", r, http.StatusOK)
	if got := decodeInto[importsports.ListInboxResponse](t, r.body); len(got.Items) != 0 || got.HasMore {
		t.Fatalf("the other company's page = %+v, want empty", got)
	}
	for _, step := range []struct {
		what string
		r    httpResp
	}{
		{"read", f.do(t, http.MethodGet, "/api/v1/imports/inbox/"+row.ID, other.AccessToken, nil)},
		{"edit", f.doWithHeaders(t, http.MethodPatch, "/api/v1/imports/inbox/"+row.ID, other.AccessToken,
			map[string]any{"version": row.Version, "payload": map[string]string{"source_key": "P9"}},
			map[string]string{"X-Command-Id": uuid.NewString(), "X-Forwarded-For": "198.51.100.11"})},
		{"dismiss", c.send(t, "/api/v1/imports/inbox/"+row.ID+"/dismiss", other.AccessToken, uuid.NewString(),
			map[string]any{"version": row.Version, "reason": "Not ours"})},
	} {
		f.wantStatus(t, "the other company's "+step.what, step.r, http.StatusNotFound)
		if code := decodeInto[struct {
			Error string `json:"error"`
		}](t, step.r.body).Error; code != importsports.ErrCodeInboxRowNotFound {
			t.Fatalf("the other company's %s = %s, want %s", step.what, step.r.body, importsports.ErrCodeInboxRowNotFound)
		}
	}
	r = f.do(t, http.MethodGet, "/api/v1/imports/inbox/"+row.ID, owner.AccessToken, nil)
	f.wantStatus(t, "the owner reads P9 after", r, http.StatusOK)
	if got := decodeInto[importsports.InboxRowDto](t, r.body); got.Status != "open" || got.Version != row.Version {
		t.Fatalf("P9 after the other company's writes = %+v, want it untouched", got)
	}
}
