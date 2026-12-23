//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); no goroutines.
//
// arch-test:no-synctest — HTTP round trips and Postgres on the real clock.

package ports_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
	inventorycommand "github.com/leadkart/leadkart-go/internal/inventory/app/command"
)

// The catalogue import kinds (workbook importer plan 2026-12-09, Task 7) through the real public
// chain and Postgres: POST /api/v1/inventory/products/bulk and /batches/bulk, landed row by row.

// A batch with an opening stock of 10 posts one inbound movement; running the same file again (a new
// import) answers it already_there, posts nothing, and leaves 10 on hand.
func TestHTTP_CatalogBulk_StockIsPostedOnce(t *testing.T) {
	t.Parallel()
	fx, _ := hosttest.NewHTTPChainFixture(t, nil)
	c := hosttest.CatalogClient{F: fx, Owner: fx.RegisterAndLogin(t, "catalogbulk")}

	productRows := []inventorycommand.ImportProductRow{
		{Key: "1001", Name: "NEMOCIN 500 INJ", HSNCode: "3004", DosageForm: "Injection", PackSize: "1 vial"},
	}
	importID := uuid.New()
	products := c.Products(t, importID, productRows...)
	hosttest.WantCatalogStates(t, "products", products, bulkimport.StateIncomplete) // no company GST rate of the row: gst_rate is a gap
	batchRows := []inventorycommand.ImportBatchRow{
		{Key: "B1", ProductKey: "1001", BatchNumber: "NB1", Expiry: "2099-03", MRP: "120.50", PurchasePrice: "80",
			OpeningStock: "10", ManufacturerName: "Medisun Labs", ManufacturingLicenceNumber: "ML-1"},
		{Key: "B2", ProductKey: "P9", BatchNumber: "NB2", OpeningStock: "4"},
	}
	first := c.Batches(t, importID, batchRows...)
	hosttest.WantCatalogStates(t, "first run", first, bulkimport.StateCreated, bulkimport.StateToFix)
	if first[1].Reasons[0].Code != bulkimport.CodeWaitingFor {
		t.Fatalf("B2 reasons = %+v, want waiting_for its product", first[1].Reasons)
	}
	stock, moves := c.OnHand(t, first[0].ID)
	if stock != 10 || len(moves) != 1 || moves[0]["type"] != "inbound" || moves[0]["reason"] != inventorycommand.OpeningStockReason {
		t.Fatalf("after the first run: on hand %d, movements %+v; want 10 and one opening inbound", stock, moves)
	}
	if moves[0]["actor_membership_id"] != c.Owner.MembershipID {
		t.Fatalf("opening stock posted by %v, want the owner %s", moves[0]["actor_membership_id"], c.Owner.MembershipID)
	}
	if moves[0]["source_reference"] != "import:"+importID.String() {
		t.Fatalf("opening stock source_reference = %v, want the import that posted it", moves[0]["source_reference"])
	}

	again := c.Batches(t, uuid.New(), batchRows...)
	hosttest.WantCatalogStates(t, "re-run", again, bulkimport.StateAlreadyThere, bulkimport.StateToFix)
	if again[0].ID != first[0].ID {
		t.Fatalf("re-run answered %s, want the landed batch %s", again[0].ID, first[0].ID)
	}
	stock, moves = c.OnHand(t, first[0].ID)
	if stock != 10 || len(moves) != 1 {
		t.Fatalf("after the re-run: on hand %d, %d movements; want 10 and still one", stock, len(moves))
	}
}

// A committed chunk sent again under its X-Command-Id is the first answer replayed: no second batch,
// no second opening movement.
func TestHTTP_CatalogBulk_ARetriedCommandReplays(t *testing.T) {
	t.Parallel()
	fx, _ := hosttest.NewHTTPChainFixture(t, nil)
	c := hosttest.CatalogClient{F: fx, Owner: fx.RegisterAndLogin(t, "catalogreplay")}
	importID := uuid.New()
	c.Products(t, importID, inventorycommand.ImportProductRow{Key: "1001", Name: "NEMOCIN 500 INJ"})
	body := bulkimport.LandingRequest[inventorycommand.ImportBatchRow]{ImportID: importID, FileName: "nemo.xlsx", LastChunk: true,
		Rows: []inventorycommand.ImportBatchRow{{Key: "B1", ProductKey: "1001", BatchNumber: "NB1", Expiry: "2099-03", OpeningStock: "6"}}}
	cmdID := uuid.NewString()

	first := c.Send(t, "/api/v1/inventory/batches/bulk", c.Owner.AccessToken, cmdID, body)
	fx.WantStatus(t, "first", first, http.StatusOK)
	if first.Header.Get("X-Idempotent-Replay") != "" {
		t.Fatal("the first answer is marked as a replay")
	}
	again := c.Send(t, "/api/v1/inventory/batches/bulk", c.Owner.AccessToken, cmdID, body)
	fx.WantStatus(t, "retry", again, http.StatusOK)
	if again.Header.Get("X-Idempotent-Replay") != "true" || string(again.Body) != string(first.Body) {
		t.Fatalf("retry: replay=%q body %s, want the first answer replayed", again.Header.Get("X-Idempotent-Replay"), again.Body)
	}
	landed := hosttest.DecodeInto[struct {
		Results []bulkimport.Landed `json:"results"`
	}](t, first.Body).Results
	if stock, moves := c.OnHand(t, landed[0].ID); stock != 6 || len(moves) != 1 {
		t.Fatalf("after a replayed chunk: on hand %d, %d movements; want 6 and one", stock, len(moves))
	}
}

// LeadKart staff import inside an impersonation session: the batch's opening stock is the operator's,
// and the ledger says so over the wire (operator_person_id, no member).
func TestHTTP_CatalogBulk_ByAnOperator(t *testing.T) {
	t.Parallel()
	fx, _ := hosttest.NewHTTPChainFixture(t, nil)
	c := hosttest.CatalogClient{F: fx, Owner: fx.RegisterAndLogin(t, "catalogop")}
	importID := uuid.New()
	c.Products(t, importID, inventorycommand.ImportProductRow{Key: "1001", Name: "NEMOCIN 500 INJ"})

	p := permission.IdentityPermissions
	opPerson := uuid.NewString()
	opTok := hosttest.MintOperatorJWTExact(t, fx, opPerson, []string{p.Platform.ImpersonationManage, p.Platform.TenantsView}, false)
	sess := fx.AuthedJSON(t, http.MethodPost, "/api/v1/platform/impersonation/sessions", opTok,
		ports.CreateImpersonationSessionRequest{TargetTenantID: c.Owner.TenantID, Reason: "catalogue import", DurationMinutes: 30})
	fx.WantStatus(t, "create session", sess, http.StatusCreated)
	session := hosttest.DecodeInto[ports.CreateImpersonationSessionResponse](t, sess.Body)

	r := c.Send(t, "/api/v1/inventory/batches/bulk", session.AccessToken, uuid.NewString(),
		bulkimport.LandingRequest[inventorycommand.ImportBatchRow]{ImportID: importID, FileName: "nemo.xlsx", LastChunk: true,
			Rows: []inventorycommand.ImportBatchRow{{Key: "B1", ProductKey: "1001", BatchNumber: "NB1", Expiry: "2099-03", OpeningStock: "3"}}})
	fx.WantStatus(t, "operator commit", r, http.StatusOK)
	landed := hosttest.DecodeInto[struct {
		Results []bulkimport.Landed `json:"results"`
	}](t, r.Body).Results
	_, moves := c.OnHand(t, landed[0].ID)
	if len(moves) != 1 || moves[0]["operator_person_id"] != opPerson || moves[0]["actor_membership_id"] != nil {
		t.Fatalf("movements = %+v, want one opening stock by the operator %s and no member", moves, opPerson)
	}
}
