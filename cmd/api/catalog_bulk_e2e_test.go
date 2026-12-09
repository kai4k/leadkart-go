//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); no goroutines.
//
// arch-test:no-synctest — HTTP round trips and Postgres on the real clock.

package main

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	inventorycommand "github.com/leadkart/leadkart-go/internal/inventory/app/command"
)

// The catalogue import kinds (workbook importer plan 2026-12-09, Task 7) through the real public
// chain and Postgres: POST /api/v1/inventory/products/bulk and /batches/bulk, landed row by row.

// catalogClient is the owner of a fresh company, importing.
type catalogClient struct {
	f     e2eFixture
	owner registeredTenant
}

func (c catalogClient) land(t *testing.T, path string, importID uuid.UUID, dryRun bool, body any) []bulkimport.Landed {
	t.Helper()
	r := c.f.doWithHeaders(t, http.MethodPost, path, c.owner.AccessToken, body,
		map[string]string{"X-Command-Id": uuid.NewString(), "X-Forwarded-For": "198.51.100.11"})
	c.f.wantStatus(t, path, r, http.StatusOK)
	out := decodeInto[struct {
		ImportID uuid.UUID           `json:"import_id"`
		Results  []bulkimport.Landed `json:"results"`
	}](t, r.body)
	if out.ImportID != importID {
		t.Fatalf("import_id = %s, want %s", out.ImportID, importID)
	}
	return out.Results
}

func (c catalogClient) products(t *testing.T, importID uuid.UUID, rows ...inventorycommand.ImportProductRow) []bulkimport.Landed {
	t.Helper()
	return c.land(t, "/api/v1/inventory/products/bulk", importID, false, bulkimport.LandingRequest[inventorycommand.ImportProductRow]{
		ImportID: importID, FileName: "nemo.xlsx", LastChunk: true, Rows: rows})
}

func (c catalogClient) batches(t *testing.T, importID uuid.UUID, rows ...inventorycommand.ImportBatchRow) []bulkimport.Landed {
	t.Helper()
	return c.land(t, "/api/v1/inventory/batches/bulk", importID, false, bulkimport.LandingRequest[inventorycommand.ImportBatchRow]{
		ImportID: importID, FileName: "nemo.xlsx", LastChunk: true, Rows: rows})
}

// onHand is the batch's on-hand stock and its ledger rows, as the API reads them.
func (c catalogClient) onHand(t *testing.T, batchID string) (int64, []map[string]any) {
	t.Helper()
	r := c.f.do(t, http.MethodGet, "/api/v1/inventory/batches/"+batchID, c.owner.AccessToken, nil)
	c.f.wantStatus(t, "GET batch", r, http.StatusOK)
	b := decodeInto[struct {
		QuantityOnHand int64 `json:"quantity_on_hand"`
	}](t, r.body)
	r = c.f.do(t, http.MethodGet, "/api/v1/inventory/batches/"+batchID+"/movements", c.owner.AccessToken, nil)
	c.f.wantStatus(t, "GET movements", r, http.StatusOK)
	m := decodeInto[struct {
		Items []map[string]any `json:"items"`
	}](t, r.body)
	return b.QuantityOnHand, m.Items
}

func catalogStates(rows []bulkimport.Landed) []bulkimport.State {
	out := make([]bulkimport.State, len(rows))
	for i, r := range rows {
		out[i] = r.State
	}
	return out
}

func wantCatalogStates(t *testing.T, what string, rows []bulkimport.Landed, want ...bulkimport.State) {
	t.Helper()
	got := catalogStates(rows)
	if len(got) != len(want) {
		t.Fatalf("%s: states %v, want %v", what, got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%s: states %v, want %v (%+v)", what, got, want, rows)
		}
	}
}

// A batch with an opening stock of 10 posts one inbound movement; running the same file again (a new
// import) answers it already_there, posts nothing, and leaves 10 on hand.
func TestE2E_CatalogBulk_StockIsPostedOnce(t *testing.T) {
	fx, _ := newE2EChainFixture(t, nil)
	c := catalogClient{f: fx, owner: fx.registerAndLogin(t, "catalogbulk")}

	productRows := []inventorycommand.ImportProductRow{
		{Key: "1001", Name: "NEMOCIN 500 INJ", HSNCode: "3004", DosageForm: "Injection", PackSize: "1 vial"},
	}
	importID := uuid.New()
	products := c.products(t, importID, productRows...)
	wantCatalogStates(t, "products", products, bulkimport.StateIncomplete) // no company GST rate of the row: gst_rate is a gap
	batchRows := []inventorycommand.ImportBatchRow{
		{Key: "B1", ProductKey: "1001", BatchNumber: "NB1", Expiry: "2099-03", MRP: "120.50", PurchasePrice: "80",
			OpeningStock: "10", ManufacturerName: "Medisun Labs", ManufacturingLicenceNumber: "ML-1"},
		{Key: "B2", ProductKey: "P9", BatchNumber: "NB2", OpeningStock: "4"},
	}
	first := c.batches(t, importID, batchRows...)
	wantCatalogStates(t, "first run", first, bulkimport.StateCreated, bulkimport.StateToFix)
	if first[1].Reasons[0].Code != bulkimport.CodeWaitingFor {
		t.Fatalf("B2 reasons = %+v, want waiting_for its product", first[1].Reasons)
	}
	stock, moves := c.onHand(t, first[0].ID)
	if stock != 10 || len(moves) != 1 || moves[0]["type"] != "inbound" || moves[0]["reason"] != inventorycommand.OpeningStockReason {
		t.Fatalf("after the first run: on hand %d, movements %+v; want 10 and one opening inbound", stock, moves)
	}
	if moves[0]["actor_membership_id"] != c.owner.MembershipID {
		t.Fatalf("opening stock posted by %v, want the owner %s", moves[0]["actor_membership_id"], c.owner.MembershipID)
	}

	again := c.batches(t, uuid.New(), batchRows...)
	wantCatalogStates(t, "re-run", again, bulkimport.StateAlreadyThere, bulkimport.StateToFix)
	if again[0].ID != first[0].ID {
		t.Fatalf("re-run answered %s, want the landed batch %s", again[0].ID, first[0].ID)
	}
	stock, moves = c.onHand(t, first[0].ID)
	if stock != 10 || len(moves) != 1 {
		t.Fatalf("after the re-run: on hand %d, %d movements; want 10 and still one", stock, len(moves))
	}
}

// A retry from the Import inbox runs inside its caller's transaction (P27): without one it is
// refused and nothing lands; inside one, the held row lands with the transaction.
func TestE2E_CatalogBulk_ARetryLandsInTheCallersTransaction(t *testing.T) {
	fx, w := newE2EChainFixture(t, nil)
	c := catalogClient{f: fx, owner: fx.registerAndLogin(t, "catalogretry")}
	importID := uuid.New()
	wantCatalogStates(t, "products", c.products(t, importID, inventorycommand.ImportProductRow{Key: "P9", Name: "LATE PRODUCT"}), bulkimport.StateIncomplete)

	inv := buildInventoryApp(fx.Pool, nil, importDeps{Ledger: importLedger(buildImportsApp(fx.Pool, time.Now)), Budget: w.BulkImport})
	tid := tenant.ID(c.owner.TenantID)
	ctx := tenancy.WithID(t.Context(), tenancy.ID(c.owner.TenantID))
	cmd := inventorycommand.ImportBatchesCommand{TenantID: tid, Retry: true,
		Actor: bulkimport.Actor{MembershipID: uuid.MustParse(c.owner.MembershipID)},
		Request: bulkimport.LandingRequest[inventorycommand.ImportBatchRow]{ImportID: importID, FileName: "nemo.xlsx",
			Rows: []inventorycommand.ImportBatchRow{{Key: "B2", ProductKey: "P9", BatchNumber: "NB2", Expiry: "2099-01", OpeningStock: "4"}}}}
	if _, err := inv.Commands.ImportBatches.Handle(ctx, cmd); err == nil {
		t.Fatal("a retry without the caller's transaction landed")
	}
	var landed bulkimport.LandingResult
	err := pg.NewTransactor(fx.Pool).WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		var err error
		landed, err = inv.Commands.ImportBatches.Handle(ctx, cmd)
		return err
	})
	if err != nil {
		t.Fatalf("retry in a transaction: %v", err)
	}
	wantCatalogStates(t, "retry", landed.Rows, bulkimport.StateIncomplete)
	if stock, moves := c.onHand(t, landed.Rows[0].ID); stock != 4 || len(moves) != 1 {
		t.Fatalf("retried batch: on hand %d, %d movements; want 4 and one", stock, len(moves))
	}
}
