//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context().
// arch-test:no-synctest — real sockets and a real database
package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/idempotency"
	companysettingsports "github.com/leadkart/leadkart-go/internal/companysettings/ports"
	"github.com/leadkart/leadkart-go/internal/documents/adapters"
	documentsquery "github.com/leadkart/leadkart-go/internal/documents/app/query"
	"github.com/leadkart/leadkart-go/internal/documents/app/sources"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
	"github.com/leadkart/leadkart-go/internal/documents/domain/rendition"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	invports "github.com/leadkart/leadkart-go/internal/inventory/ports"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
	purchaseports "github.com/leadkart/leadkart-go/internal/purchase/ports"
)

// echoRenderer stands in for Gotenberg: a converted page is one PDF page object followed by the HTML
// it was given, and a merge is its files one after another, so a test reads what was printed.
func echoRenderer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(8 << 20); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		merge := strings.HasSuffix(r.URL.Path, "/merge")
		if !merge {
			_, _ = io.WriteString(w, "%PDF-1.7\n1 0 obj<</Type /Page>>\n")
		}
		for _, header := range r.MultipartForm.File["files"] {
			if !merge && header.Filename != "index.html" {
				continue
			}
			file, err := header.Open()
			if err != nil {
				return
			}
			_, _ = io.Copy(w, file)
			_ = file.Close()
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// newSourcesFixture is the server with the documents module composed as production composes it, with
// Purchase beside it and the echo renderer.
func newSourcesFixture(t *testing.T) e2eFixture {
	t.Helper()
	pool := startWiredPostgresForHTTP(t)
	cfg := config.Defaults()
	cfg.JWT = config.JWTConfig{KeyID: "test-k1", SigningKey: "0123456789abcdef0123456789abcdef"}
	cfg.HTTP.TrustedProxies = "127.0.0.0/8"
	cfg.RateLimit.Login = config.RouteLimit{PerMinute: 60000, Burst: 1000}
	cfg.RateLimit.CreateUser = generousCreateUser
	cfg.Identity.StaffMfa = config.StaffMfaOptional
	wiring, err := wireIdentity(newHostDeps(pool, newTestHybridCache(t), nil, time.Now), cfg)
	require.NoError(t, err)
	mw, err := buildPublicChain(cfg, silentLogger(), idempotency.NewPostgresStore(pool), wiring.Issuer, time.Now, nil)
	require.NoError(t, err)
	documents, err := wireDocuments(config.DocumentsConfig{GotenbergURL: echoRenderer(t).URL, RenderTimeout: 5 * time.Second},
		depsOf(pool, time.Now), &memoryObjects{objects: map[string][]byte{}})
	require.NoError(t, err)
	srv := httptest.NewServer(mw(newServer(silentLogger(), wiring.App, wirePlatform(depsOf(pool, time.Now)), wireInventory(depsOf(pool, nil)), wireCrm(depsOf(pool, time.Now)),
		wireTasks(depsOf(pool, nil)), wireDispatch(depsOf(pool, nil)), wireOrders(depsOf(pool, nil)), wireNotifications(depsOf(pool, nil)), wireCompanySettings(depsOf(pool, nil)),
		wiring.Issuer, wiring.StampValidator,
		withAudit(audit.NewWriter(pool, silentLogger(), time.Now), silentLogger(), otel.GetMeterProvider(), time.Now),
		withPurchase(wirePurchase(depsOf(pool, time.Now))),
		withDocuments(documents))))
	t.Cleanup(srv.Close)
	return e2eFixture{URL: srv.URL, Issuer: wiring.Issuer, Pool: pool, app: wiring.App, persons: wiring.Persons, stamps: wiring.StampCache}
}

// printed fetches one document and answers the text of its PDF.
func (f e2eFixture) printed(t *testing.T, token, path string) string {
	t.Helper()
	r := f.authedJSON(t, http.MethodGet, "/api/v1/documents/"+path, token, nil)
	f.wantStatus(t, "print "+path, r, http.StatusOK)
	require.Equal(t, "application/pdf", r.header.Get("Content-Type"))
	return string(r.body)
}

// archived reads the kept one-copy file of one version of a record.
func (f e2eFixture) archived(t *testing.T, tenantID, slug, sourceID string, version int64) error {
	t.Helper()
	_, err := adapters.NewRenditionRepository(depsOf(f.Pool, time.Now).Tx).GetByKey(t.Context(), tenant.ID(tenantID),
		rendition.Key{Kind: kind.Slug(slug), SourceID: sourceID, SourceVersion: version, Variant: rendition.VariantShare})
	return err
}

const pageObjectMark = "/Type /Page"

func TestE2E_PurchaseDocuments(t *testing.T) {
	t.Parallel()
	r := purchaseRigOn(t, newSourcesFixture(t))
	f, tok := r.f, r.tok

	po := r.placedOrder(t)
	first := f.printed(t, tok, "purchase-order/"+po)
	assert.Contains(t, first, "Purchase order")
	assert.Contains(t, first, "Sun Remedies")
	assert.NotContains(t, first, `class="band"`)
	versionOf := func() int64 {
		version, _ := r.get(t, "/orders/"+po)["version"].(float64)
		return int64(version)
	}
	placed := versionOf()
	require.NoError(t, f.archived(t, r.reg.TenantID, "purchase-order", po, placed))

	st, out := r.post(t, "/orders/"+po+"/cancel", map[string]any{"reason": "ordered twice"})
	require.Equal(t, http.StatusOK, st, "cancel: %v", out)
	cancelled := f.printed(t, tok, "purchase-order/"+po)
	assert.Contains(t, cancelled, `<div class="band">Cancelled</div>`)
	require.NotEqual(t, placed, versionOf())
	assert.NoError(t, f.archived(t, r.reg.TenantID, "purchase-order", po, versionOf()), "the new version has its own file")
	assert.NoError(t, f.archived(t, r.reg.TenantID, "purchase-order", po, placed), "the earlier file stays beside it")

	st, out = r.post(t, "/materials", purchaseports.MaterialRequest{Name: ptr("Carton 10x10"), Unit: ptr("nos"), HSN: ptr("4819"), GSTRateBps: intPtr(1800)})
	require.Equal(t, http.StatusCreated, st, "material: %v", out)
	material, _ := out["id"].(string)
	st, out = r.post(t, "/materials/"+material+"/adjustments", purchaseports.MaterialAdjustRequest{Delta: 500, Reason: "opening stock"})
	require.Equal(t, http.StatusOK, st, "stock: %v", out)
	st, out = r.post(t, "/job-work-challans", purchaseports.ChallanRequest{JobWorkerID: r.supplierID, ChallanDate: purchaseToday(), Purpose: "packing",
		Lines: []purchaseports.ChallanLineRequest{{MaterialID: material, QtySent: 400, ValuePaise: 80000}}})
	require.Equal(t, http.StatusCreated, st, "challan: %v", out)
	challan, _ := out["id"].(string)

	all := f.printed(t, tok, "job-work-challan/"+challan)
	assert.Equal(t, 3, strings.Count(all, pageObjectMark), "Rule 55 goes in triplicate")
	share := f.printed(t, tok, "job-work-challan/"+challan+"?variant=share")
	assert.Equal(t, 1, strings.Count(share, pageObjectMark))

	_, nobody := f.createMemberAndLogin(t, r.reg, "clerk")
	denied := f.authedJSON(t, http.MethodGet, "/api/v1/documents/purchase-order/"+po, nobody, nil)
	f.wantStatus(t, "without purchase.orders.read", denied, http.StatusForbidden)
}

func TestE2E_DepositSlipDocument(t *testing.T) {
	t.Parallel()
	f := newSourcesFixture(t)
	owner := f.registerAndLogin(t, "slip-print")
	lead := f.seedLeadAssignedTo(t, owner.TenantID, uuid.NewString())
	_, orderID := f.quoteAndOrder(t, owner.AccessToken, lead)

	banked := f.authedJSON(t, http.MethodPost, "/api/v1/company/bank-accounts", owner.AccessToken, companysettingsports.BankAccountRequest{
		Name: "HDFC current", Bank: "HDFC Bank", Branch: "Andheri", IFSC: "HDFC0000123", AccountNumber: "50100012345678"})
	f.wantStatus(t, "bank account", banked, http.StatusCreated)
	var account companysettingsports.BankAccountDto
	require.NoError(t, json.Unmarshal(banked.body, &account))

	day := time.Now().UTC().AddDate(0, 0, -1).Format(time.DateOnly)
	var cheques []string
	for _, number := range []string{"004601", "004602"} {
		logged := f.authedJSON(t, http.MethodPost, "/api/v1/orders/cheques", owner.AccessToken, ordersports.RecordChequeRequest{
			CustomerLeadID: lead, Number: number, DraweeBank: "HDFC Bank", DrawerName: "Sharma Medicos", AmountPaise: 25000,
			ChequeDate: day, ReceivedOn: day, Allocations: []ordersports.ChequeAllocationDto{{OrderID: orderID, AmountPaise: 25000}},
		})
		f.wantStatus(t, "cheque "+number, logged, http.StatusCreated)
		var cheque ordersports.ChequeDto
		require.NoError(t, json.Unmarshal(logged.body, &cheque))
		cheques = append(cheques, cheque.ID)
	}
	made := f.authedJSON(t, http.MethodPost, "/api/v1/orders/deposit-slips", owner.AccessToken,
		ordersports.CreateDepositSlipRequest{BankAccountID: account.ID, ChequeIDs: cheques})
	f.wantStatus(t, "slip", made, http.StatusCreated)
	var slip ordersports.DepositSlipDto
	require.NoError(t, json.Unmarshal(made.body, &slip))

	text := f.printed(t, owner.AccessToken, "deposit-slip/"+slip.ID)
	assert.Contains(t, text, "50100012345678", "the bank is given the whole account number")
	assert.Contains(t, text, "004601")
	assert.Contains(t, text, "004602")

	_, nobody := f.createMemberAndLogin(t, owner, "rep")
	denied := f.authedJSON(t, http.MethodGet, "/api/v1/documents/deposit-slip/"+slip.ID, nobody, nil)
	f.wantStatus(t, "without reconcile", denied, http.StatusForbidden)
}

// A debit note prints once its goods have left: the return is saved, Inventory confirms it, and the
// note goes out with its own number.
func TestE2E_DebitNoteDocument(t *testing.T) {
	t.Parallel()
	r := purchaseRigOn(t, newSourcesFixture(t))
	f, tok := r.f, r.tok
	grn, _ := r.creditBills(t)
	batchID, _, _ := r.batchOf(t, grn)
	moved := f.authedJSON(t, http.MethodPost, "/api/v1/inventory/batches/"+batchID+"/movements", tok,
		invports.LogMovementRequest{Type: "quarantine", Quantity: 10, Reason: "expired in transit"})
	f.wantStatus(t, "quarantine", moved, http.StatusCreated)
	st, out := r.post(t, "/debit-notes", purchaseports.DebitNoteRequest{SupplierID: r.supplierID, Reason: "expired",
		Lines: []purchaseports.DebitNoteLineRequest{{ProductID: r.productID, BatchID: batchID, Qty: 10}}})
	require.Equal(t, http.StatusCreated, st, "debit note: %v", out)
	note, _ := out["id"].(string)
	issued := r.waitStatus(t, "/debit-notes/"+note, "issued")

	text := f.printed(t, tok, "debit-note/"+note)

	assert.Contains(t, text, "Debit note")
	assert.Contains(t, text, "DN-0001")
	assert.Contains(t, text, "Sun Remedies")
	assert.Contains(t, text, "LOT-1", "the batch that went back")
	version, _ := issued["version"].(float64)
	require.NoError(t, f.archived(t, r.reg.TenantID, "debit-note", note, int64(version)))

	_, nobody := f.createMemberAndLogin(t, r.reg, "clerk")
	denied := f.authedJSON(t, http.MethodGet, "/api/v1/documents/debit-note/"+note, nobody, nil)
	f.wantStatus(t, "without purchase read", denied, http.StatusForbidden)
}

// A statement or report is printed with the company's letterhead and not kept.
func TestE2E_RenderUnarchivedIsComposed(t *testing.T) {
	t.Parallel()
	f := newSourcesFixture(t)
	owner := f.registerAndLogin(t, "unarchived-co")
	documents, err := wireDocuments(config.DocumentsConfig{GotenbergURL: echoRenderer(t).URL, RenderTimeout: 5 * time.Second},
		depsOf(f.Pool, time.Now), &memoryObjects{objects: map[string][]byte{}})
	require.NoError(t, err)
	data := &sources.PurchaseOrderData{ExpectedOn: "31-12-2026"}

	pdf, err := documents.Queries.RenderUnarchived.Handle(t.Context(), documentsquery.RenderUnarchivedQuery{
		TenantID: tenant.ID(owner.TenantID), Template: "purchase-order", Data: data, Day: time.Now(),
	})

	require.NoError(t, err)
	assert.NotEmpty(t, data.Letterhead.LegalName)
	assert.Contains(t, string(pdf), "31-12-2026")
}
