//go:build integration

// The printed documents over the host's real bridges: each kind reads the record its owning module
// wrote, which the module's own component tests fake (ADR 0062).
//
// SQL-CONTRACT COVERAGE for this file (ADR 0062): none of its own — the SQL is proven in each
// module's adapters/.
//
// arch-test:no-timeout-needed — per-test database clone + package-level `-timeout` bound execution.
package host_test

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
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	companysettingsports "github.com/leadkart/leadkart-go/internal/companysettings/ports"
	documentsquery "github.com/leadkart/leadkart-go/internal/documents/app/query"
	"github.com/leadkart/leadkart-go/internal/documents/app/sources"
	"github.com/leadkart/leadkart-go/internal/host"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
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
func newSourcesFixture(t *testing.T) hosttest.HTTPFixture {
	t.Helper()
	pool := hosttest.StartWiredPostgresForHTTP(t)
	cfg := config.Defaults()
	cfg.JWT = config.JWTConfig{KeyID: "test-k1", SigningKey: "0123456789abcdef0123456789abcdef"}
	cfg.HTTP.TrustedProxies = "127.0.0.0/8"
	cfg.RateLimit.Login = config.RouteLimit{PerMinute: 60000, Burst: 1000}
	cfg.RateLimit.CreateUser = hosttest.GenerousCreateUser
	cfg.Identity.StaffMfa = config.StaffMfaOptional
	wiring, err := host.WireIdentity(host.NewDeps(pool, hosttest.NewTestHybridCache(t), nil, time.Now), cfg)
	require.NoError(t, err)
	mw, err := host.BuildPublicChain(cfg, hosttest.SilentLogger(), idempotency.NewPostgresStore(pool), wiring.Issuer, time.Now, nil)
	require.NoError(t, err)
	documents, err := host.WireDocuments(config.DocumentsConfig{GotenbergURL: echoRenderer(t).URL, RenderTimeout: 5 * time.Second},
		hosttest.DepsOf(pool, time.Now), &hosttest.MemoryObjects{Objects: map[string][]byte{}})
	require.NoError(t, err)
	srv := httptest.NewServer(mw(host.NewServer(hosttest.SilentLogger(), wiring.App, host.WirePlatform(hosttest.DepsOf(pool, time.Now)), host.WireInventory(hosttest.DepsOf(pool, nil)), host.WireCrm(hosttest.DepsOf(pool, time.Now)),
		host.WireTasks(hosttest.DepsOf(pool, nil)), host.WireDispatch(hosttest.DepsOf(pool, nil)), host.WireOrders(hosttest.DepsOf(pool, nil)), host.WireNotifications(hosttest.DepsOf(pool, nil)), host.WireCompanySettings(hosttest.DepsOf(pool, nil)),
		wiring.Issuer, wiring.StampValidator,
		host.WithAudit(audit.NewWriter(pool, hosttest.SilentLogger(), time.Now), hosttest.SilentLogger(), otel.GetMeterProvider(), time.Now),
		host.WithPurchase(host.WirePurchase(hosttest.DepsOf(pool, time.Now))),
		host.WithDocuments(documents))))
	t.Cleanup(srv.Close)
	return hosttest.HTTPFixture{URL: srv.URL, Issuer: wiring.Issuer, Pool: pool, App: wiring.App, Persons: wiring.Persons, Stamps: wiring.StampCache}
}

const pageObjectMark = "/Type /Page"

func TestHTTP_PurchaseDocuments(t *testing.T) {
	t.Parallel()
	r := hosttest.PurchaseRigOn(t, newSourcesFixture(t))
	f, tok := r.F, r.Tok

	po := r.PlacedOrder(t)
	first := f.Printed(t, tok, "purchase-order/"+po)
	assert.Contains(t, first, "Purchase order")
	assert.Contains(t, first, "Sun Remedies")
	assert.NotContains(t, first, `class="band"`)
	versionOf := func() int64 {
		version, _ := r.Get(t, "/orders/"+po)["version"].(float64)
		return int64(version)
	}
	placed := versionOf()
	require.NoError(t, f.Archived(t, r.Reg.TenantID, "purchase-order", po, placed))

	st, out := r.Post(t, "/orders/"+po+"/cancel", map[string]any{"reason": "ordered twice"})
	require.Equal(t, http.StatusOK, st, "cancel: %v", out)
	cancelled := f.Printed(t, tok, "purchase-order/"+po)
	assert.Contains(t, cancelled, `<div class="band">Cancelled</div>`)
	require.NotEqual(t, placed, versionOf())
	assert.NoError(t, f.Archived(t, r.Reg.TenantID, "purchase-order", po, versionOf()), "the new version has its own file")
	assert.NoError(t, f.Archived(t, r.Reg.TenantID, "purchase-order", po, placed), "the earlier file stays beside it")

	st, out = r.Post(t, "/materials", purchaseports.MaterialRequest{Name: hosttest.Ptr("Carton 10x10"), Unit: hosttest.Ptr("nos"), HSN: hosttest.Ptr("4819"), GSTRateBps: hosttest.IntPtr(1800)})
	require.Equal(t, http.StatusCreated, st, "material: %v", out)
	material, _ := out["id"].(string)
	st, out = r.Post(t, "/materials/"+material+"/adjustments", purchaseports.MaterialAdjustRequest{Delta: 500, Reason: "opening stock"})
	require.Equal(t, http.StatusOK, st, "stock: %v", out)
	st, out = r.Post(t, "/job-work-challans", purchaseports.ChallanRequest{JobWorkerID: r.SupplierID, ChallanDate: hosttest.PurchaseToday(), Purpose: "packing",
		Lines: []purchaseports.ChallanLineRequest{{MaterialID: material, QtySent: 400, ValuePaise: 80000}}})
	require.Equal(t, http.StatusCreated, st, "challan: %v", out)
	challan, _ := out["id"].(string)

	all := f.Printed(t, tok, "job-work-challan/"+challan)
	assert.Equal(t, 3, strings.Count(all, pageObjectMark), "Rule 55 goes in triplicate")
	share := f.Printed(t, tok, "job-work-challan/"+challan+"?variant=share")
	assert.Equal(t, 1, strings.Count(share, pageObjectMark))

	_, nobody := f.CreateMemberAndLogin(t, r.Reg, "clerk")
	denied := f.AuthedJSON(t, http.MethodGet, "/api/v1/documents/purchase-order/"+po, nobody, nil)
	f.WantStatus(t, "without purchase.orders.read", denied, http.StatusForbidden)
}

func TestHTTP_DepositSlipDocument(t *testing.T) {
	t.Parallel()
	f := newSourcesFixture(t)
	owner := f.RegisterAndLogin(t, "slip-print")
	lead := f.SeedLeadAssignedTo(t, owner.TenantID, uuid.NewString())
	_, orderID := f.QuoteAndOrder(t, owner.AccessToken, lead)

	banked := f.AuthedJSON(t, http.MethodPost, "/api/v1/company/bank-accounts", owner.AccessToken, companysettingsports.BankAccountRequest{
		Name: "HDFC current", Bank: "HDFC Bank", Branch: "Andheri", IFSC: "HDFC0000123", AccountNumber: "50100012345678"})
	f.WantStatus(t, "bank account", banked, http.StatusCreated)
	var account companysettingsports.BankAccountDto
	require.NoError(t, json.Unmarshal(banked.Body, &account))

	day := time.Now().UTC().AddDate(0, 0, -1).Format(time.DateOnly)
	var cheques []string
	for _, number := range []string{"004601", "004602"} {
		logged := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/cheques", owner.AccessToken, ordersports.RecordChequeRequest{
			CustomerLeadID: lead, Number: number, DraweeBank: "HDFC Bank", DrawerName: "Sharma Medicos", AmountPaise: 25000,
			ChequeDate: day, ReceivedOn: day, Allocations: []ordersports.ChequeAllocationDto{{OrderID: orderID, AmountPaise: 25000}},
		})
		f.WantStatus(t, "cheque "+number, logged, http.StatusCreated)
		var cheque ordersports.ChequeDto
		require.NoError(t, json.Unmarshal(logged.Body, &cheque))
		cheques = append(cheques, cheque.ID)
	}
	made := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/deposit-slips", owner.AccessToken,
		ordersports.CreateDepositSlipRequest{BankAccountID: account.ID, ChequeIDs: cheques})
	f.WantStatus(t, "slip", made, http.StatusCreated)
	var slip ordersports.DepositSlipDto
	require.NoError(t, json.Unmarshal(made.Body, &slip))

	text := f.Printed(t, owner.AccessToken, "deposit-slip/"+slip.ID)
	assert.Contains(t, text, "50100012345678", "the bank is given the whole account number")
	assert.Contains(t, text, "004601")
	assert.Contains(t, text, "004602")

	_, nobody := f.CreateMemberAndLogin(t, owner, "rep")
	denied := f.AuthedJSON(t, http.MethodGet, "/api/v1/documents/deposit-slip/"+slip.ID, nobody, nil)
	f.WantStatus(t, "without reconcile", denied, http.StatusForbidden)
}

// A debit note prints once its goods have left: the return is saved, Inventory confirms it, and the
// note goes out with its own number.
func TestHTTP_DebitNoteDocument(t *testing.T) {
	t.Parallel()
	r := hosttest.PurchaseRigOn(t, newSourcesFixture(t))
	f, tok := r.F, r.Tok
	grn, _ := r.CreditBills(t)
	batchID, _, _ := r.BatchOf(t, grn)
	moved := f.AuthedJSON(t, http.MethodPost, "/api/v1/inventory/batches/"+batchID+"/movements", tok,
		invports.LogMovementRequest{Type: "quarantine", Quantity: 10, Reason: "expired in transit"})
	f.WantStatus(t, "quarantine", moved, http.StatusCreated)
	st, out := r.Post(t, "/debit-notes", purchaseports.DebitNoteRequest{SupplierID: r.SupplierID, Reason: "expired",
		Lines: []purchaseports.DebitNoteLineRequest{{ProductID: r.ProductID, BatchID: batchID, Qty: 10}}})
	require.Equal(t, http.StatusCreated, st, "debit note: %v", out)
	note, _ := out["id"].(string)
	issued := r.WaitStatus(t, "/debit-notes/"+note, "issued")

	text := f.Printed(t, tok, "debit-note/"+note)

	assert.Contains(t, text, "Debit note")
	assert.Contains(t, text, "DN-0001")
	assert.Contains(t, text, "Sun Remedies")
	assert.Contains(t, text, "LOT-1", "the batch that went back")
	version, _ := issued["version"].(float64)
	require.NoError(t, f.Archived(t, r.Reg.TenantID, "debit-note", note, int64(version)))

	_, nobody := f.CreateMemberAndLogin(t, r.Reg, "clerk")
	denied := f.AuthedJSON(t, http.MethodGet, "/api/v1/documents/debit-note/"+note, nobody, nil)
	f.WantStatus(t, "without purchase read", denied, http.StatusForbidden)
}

// A statement or report is printed with the company's letterhead and not kept.
func TestHTTP_RenderUnarchivedIsComposed(t *testing.T) {
	t.Parallel()
	f := newSourcesFixture(t)
	owner := f.RegisterAndLogin(t, "unarchived-co")
	documents, err := host.WireDocuments(config.DocumentsConfig{GotenbergURL: echoRenderer(t).URL, RenderTimeout: 5 * time.Second},
		hosttest.DepsOf(f.Pool, time.Now), &hosttest.MemoryObjects{Objects: map[string][]byte{}})
	require.NoError(t, err)
	data := &sources.PurchaseOrderData{ExpectedOn: "31-12-2026"}

	pdf, err := documents.Queries.RenderUnarchived.Handle(t.Context(), documentsquery.RenderUnarchivedQuery{
		TenantID: tenancy.ID(owner.TenantID), Template: "purchase-order", Data: data, Day: time.Now(),
	})

	require.NoError(t, err)
	assert.NotEmpty(t, data.Letterhead.LegalName)
	assert.Contains(t, string(pdf), "31-12-2026")
}

// Each sales record prints from the facts the bridges read, and not for a member without its permission.
func TestHTTP_SalesDocuments(t *testing.T) {
	t.Parallel()
	r := hosttest.NewTxRigAt(t, newSourcesFixture(t), "sales-print")
	f, tok := r.F, r.Tok
	o, _, _ := r.OneLine(t, "PRINT-1", 100)
	invoiceID := hosttest.ReadOrder(t, f, tok, o.OrderID).InvoiceID
	require.NotEmpty(t, invoiceID)

	minted := f.AuthedJSON(t, http.MethodPost, o.OrderPath+"/credit-notes", tok, hosttest.CreditLine("damaged carton", 100))
	f.WantStatus(t, "credit note", minted, http.StatusCreated)
	var notes ordersports.ListCreditNotesResponse
	listed := f.AuthedJSON(t, http.MethodGet, o.OrderPath+"/credit-notes", tok, nil)
	require.NoError(t, json.Unmarshal(listed.Body, &notes))
	require.Len(t, notes.CreditNotes, 1)

	var receipts ordersports.ListReceiptsResponse
	paid := f.AuthedJSON(t, http.MethodGet, hosttest.ReceiptsPath, tok, nil)
	require.NoError(t, json.Unmarshal(paid.Body, &receipts))
	require.NotEmpty(t, receipts.Items)

	for path, title := range map[string]string{
		"invoice/" + invoiceID:                   "Tax invoice",
		"credit-note/" + notes.CreditNotes[0].ID: "Credit note",
		"receipt/" + receipts.Items[0].ID:        "Receipt",
		"packing-slip/" + o.NoteID:               "Packing slip",
		"customer-statement/" + hosttest.ReadOrder(t, f, tok, o.OrderID).CustomerLeadID: "Statement of account",
	} {
		assert.Contains(t, f.Printed(t, tok, path), title, path)
		_, nobody := f.CreateMemberAndLogin(t, hosttest.RegisteredTenant{TenantID: r.Tid, AccessToken: tok}, "clerk-"+path[:3]+title[:1])
		denied := f.AuthedJSON(t, http.MethodGet, "/api/v1/documents/"+path, nobody, nil)
		f.WantStatus(t, "without its permission: "+path, denied, http.StatusForbidden)
	}
}
