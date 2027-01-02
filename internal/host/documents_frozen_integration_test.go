//go:build integration

// A reprint shows what was true at issue (PBI-83): each record prints the same after the company and
// the customer change.
//
// SQL-CONTRACT COVERAGE for this file (ADR 0062): none of its own — the SQL is proven in each
// module's adapters/.
//
// arch-test:no-timeout-needed — per-test database clone + package-level `-timeout` bound execution.
package host_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	companysettingsports "github.com/leadkart/leadkart-go/internal/companysettings/ports"
	crmcommand "github.com/leadkart/leadkart-go/internal/crm/app/command"
	crmports "github.com/leadkart/leadkart-go/internal/crm/ports"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	invports "github.com/leadkart/leadkart-go/internal/inventory/ports"
	ordersadapters "github.com/leadkart/leadkart-go/internal/orders/adapters"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customerlicence"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
	purchaseports "github.com/leadkart/leadkart-go/internal/purchase/ports"
)

func TestHTTP_SalesReprintsKeepTheParties(t *testing.T) {
	t.Parallel()
	r := hosttest.NewTxRigAt(t, newSourcesFixture(t), "reprint")
	f, tok := r.F, r.Tok
	o, _, _ := r.OneLine(t, "FROZEN-1", 100)
	lead := hosttest.ReadOrder(t, f, tok, o.OrderID).CustomerLeadID

	var receipts ordersports.ListReceiptsResponse
	paid := f.AuthedJSON(t, http.MethodGet, hosttest.ReceiptsPath, tok, nil)
	require.NoError(t, json.Unmarshal(paid.Body, &receipts))
	require.NotEmpty(t, receipts.Items)

	paths := []string{"receipt/" + receipts.Items[0].ID, "packing-slip/" + o.NoteID}
	issued := map[string]string{}
	for _, path := range paths {
		issued[path] = f.Printed(t, tok, path)
	}

	saved := f.DoWithHeaders(t, http.MethodPut, "/api/v1/company/document-settings", tok,
		map[string]any{"phone": "9876500009", "signatory_name": "New Signatory", "expected_version": 0},
		map[string]string{"X-Command-Id": uuid.NewString()})
	f.WantStatus(t, "change what the company prints", saved, http.StatusOK)
	moved := f.AuthedJSON(t, http.MethodPatch, "/api/v1/crm/leads/"+lead, tok,
		crmports.UpdateLeadRequest{AddressLine1: hosttest.Ptr("7 New Road"), City: hosttest.Ptr("Mysuru")})
	f.WantStatus(t, "move the customer", moved, http.StatusOK)

	for _, path := range paths {
		assert.JSONEq(t, issued[path], f.Printed(t, tok, path), path)
	}
}

func TestHTTP_DepositSlipReprintKeepsTheAccount(t *testing.T) {
	t.Parallel()
	f := newSourcesFixture(t)
	owner := f.RegisterAndLogin(t, "slip-frozen")
	slip, account := draftDepositSlip(t, f, owner)
	banked := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/deposit-slips/"+slip.ID+"/deposits", owner.AccessToken, ordersports.DepositSlipDayRequest{})
	f.WantStatus(t, "deposit", banked, http.StatusOK)
	slipID := slip.ID
	issued := f.Printed(t, owner.AccessToken, "deposit-slip/"+slipID)

	changed := f.AuthedJSON(t, http.MethodPut, "/api/v1/company/bank-accounts/"+account.ID, owner.AccessToken, companysettingsports.BankAccountRequest{
		Name: "ICICI current", Bank: "ICICI Bank", Branch: "Powai", IFSC: "ICIC0000123", AccountNumber: "000999888777"})
	f.WantStatus(t, "change the account", changed, http.StatusOK)

	assert.JSONEq(t, issued, f.Printed(t, owner.AccessToken, "deposit-slip/"+slipID))
}

// Purchase orders, challans and debit notes reprint as issued, and the purchase register and ITC-04 name the
// supplier as it stood then.
func TestHTTP_PurchaseReprintsKeepTheParties(t *testing.T) {
	t.Parallel()
	r := hosttest.PurchaseRigOn(t, newSourcesFixture(t))
	f, tok := r.F, r.Tok

	placed := r.PlacedOrder(t)
	st, out := r.Post(t, "/orders", purchaseports.PurchaseOrderRequest{SupplierID: r.SupplierID, Lines: []purchaseports.POLineRequest{
		{Kind: "product", ItemID: r.ProductID, OrderedQty: 10, RatePaise: 5000}}})
	require.Equal(t, http.StatusCreated, st, "draft order: %v", out)
	dropped, _ := out["id"].(string)
	st, out = r.Post(t, "/orders/"+dropped+"/cancel", map[string]any{"reason": "ordered twice"})
	require.Equal(t, http.StatusOK, st, "cancel: %v", out)

	st, out = r.Post(t, "/materials", purchaseports.MaterialRequest{Name: hosttest.Ptr("Carton 10x10"), Unit: hosttest.Ptr("nos"), HSN: hosttest.Ptr("4819"), GSTRateBps: hosttest.IntPtr(1800)})
	require.Equal(t, http.StatusCreated, st, "material: %v", out)
	material, _ := out["id"].(string)
	st, out = r.Post(t, "/materials/"+material+"/adjustments", purchaseports.MaterialAdjustRequest{Delta: 500, Reason: "opening stock"})
	require.Equal(t, http.StatusOK, st, "stock: %v", out)
	st, out = r.Post(t, "/job-work-challans", purchaseports.ChallanRequest{JobWorkerID: r.SupplierID, ChallanDate: hosttest.PurchaseToday(), Purpose: "packing",
		Lines: []purchaseports.ChallanLineRequest{{MaterialID: material, QtySent: 400, ValuePaise: 80000}}})
	require.Equal(t, http.StatusCreated, st, "challan: %v", out)
	challan, _ := out["id"].(string)

	grn, _ := r.CreditBills(t, 20)
	batchID, _, _ := r.BatchOf(t, grn)
	moved := f.AuthedJSON(t, http.MethodPost, "/api/v1/inventory/batches/"+batchID+"/movements", tok,
		invports.LogMovementRequest{Type: "quarantine", Quantity: 10, Reason: "expired in transit"})
	f.WantStatus(t, "quarantine", moved, http.StatusCreated)
	st, out = r.Post(t, "/debit-notes", purchaseports.DebitNoteRequest{SupplierID: r.SupplierID, Reason: "expired",
		Lines: []purchaseports.DebitNoteLineRequest{{ProductID: r.ProductID, BatchID: batchID, Qty: 10}}})
	require.Equal(t, http.StatusCreated, st, "debit note: %v", out)
	note, _ := out["id"].(string)
	r.WaitStatus(t, "/debit-notes/"+note, "issued")

	paths := []string{"purchase-order/" + placed, "purchase-order/" + dropped, "job-work-challan/" + challan, "debit-note/" + note}
	issued := map[string]string{}
	for _, path := range paths {
		issued[path] = f.Printed(t, tok, path)
	}
	period := "?from=" + hosttest.PurchaseToday() + "&to=" + hosttest.PurchaseToday()
	register := r.Get(t, "/reports/purchase-registers"+period)["rows"]
	lines := r.Get(t, "/reports/purchase-lines"+period)["rows"]
	returns := r.Get(t, "/job-work-returns"+period)
	require.NotEmpty(t, register)
	require.NotEmpty(t, lines)

	saved := f.DoWithHeaders(t, http.MethodPut, "/api/v1/company/document-settings", tok,
		map[string]any{"phone": "9876500009", "signatory_name": "New Signatory", "expected_version": 0},
		map[string]string{"X-Command-Id": uuid.NewString()})
	f.WantStatus(t, "change what the company prints", saved, http.StatusOK)
	st, out = r.Patch(t, "/suppliers/"+r.SupplierID, purchaseports.SupplierRequest{
		Name: hosttest.Ptr("Moon Remedies"), Address: hosttest.Ptr("9 New Road"), DrugLicence: hosttest.Ptr("MH-21B-99999")})
	require.Equal(t, http.StatusOK, st, "change the supplier: %v", out)

	for _, path := range paths {
		assert.JSONEq(t, issued[path], f.Printed(t, tok, path), path)
	}
	assert.Equal(t, register, r.Get(t, "/reports/purchase-registers"+period)["rows"], "purchase register")
	assert.Equal(t, lines, r.Get(t, "/reports/purchase-lines"+period)["rows"], "purchase lines")
	assert.Equal(t, returns, r.Get(t, "/job-work-returns"+period), "ITC-04")
}

// A credit note against an imported opening bill is viewed and printed like any other, and keeps the
// parties and the medicine's name it was issued with.
func TestHTTP_SalesReprintsKeepTheOpeningBillNote(t *testing.T) {
	t.Parallel()
	r := hosttest.NewTxRigAt(t, newSourcesFixture(t), "opening-note")
	f, tok := r.F, r.Tok
	statutory := f.AuthedJSON(t, http.MethodPatch, "/api/v1/tenants/"+r.Tid+"/statutory", tok,
		map[string]any{"gst_number": "27AAPFU0939F1ZV", "pan_number": "AAPFU0939F"})
	f.WantStatus(t, "register the company for GST", statutory, http.StatusOK)
	productID := hosttest.InvCreateProduct(t, f, tok, "OPENING-1", nil)
	batchID := r.Batch(t, productID, "LOT-O1", 100)

	land := func(path string, body any) bulkimport.Landed {
		res := f.DoWithHeaders(t, http.MethodPost, path, tok, body, map[string]string{"X-Command-Id": uuid.NewString()})
		f.WantStatus(t, path, res, http.StatusOK)
		rows := hosttest.DecodeInto[hosttest.LandedAnswer](t, res.Body).Results
		require.Len(t, rows, 1)
		hosttest.WantLanded(t, path, rows[0])
		return rows[0]
	}
	customer := land("/api/v1/crm/customers/bulk", bulkimport.LandingRequest[crmcommand.ImportCustomerRow]{
		ImportID: uuid.New(), FileName: "c.xlsx", LastChunk: true, Rows: []crmcommand.ImportCustomerRow{{
			Key: "C1", Name: "Sharma Medicals", Phone: "9876500011", AddressLine1: "1 Old Road", City: "Pune", State: "Maharashtra", Pincode: "411001"}}})
	land("/api/v1/orders/customer-accounts/bulk", bulkimport.LandingRequest[orderscommand.ImportCustomerAccountRow]{
		ImportID: uuid.New(), FileName: "c.xlsx", LastChunk: true, Rows: []orderscommand.ImportCustomerAccountRow{{Key: "C1", CreditLimit: "50000", TermsDays: "30"}}})
	bill := land("/api/v1/orders/opening-receivables/bulk", bulkimport.LandingRequest[orderscommand.ImportOpeningReceivableRow]{
		ImportID: uuid.New(), FileName: "c.xlsx", LastChunk: true, Rows: []orderscommand.ImportOpeningReceivableRow{{
			Key: "C1|INV-1", PartyKey: "C1", BillNumber: "INV-1", BillDate: "2026-04-10", BillAmount: "3000", OpenAmount: "2500"}}})

	minted := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/opening-receivables/"+bill.ID+"/credit-notes", tok,
		ordersports.MintOpeningCreditNoteRequest{Reason: "expired stock", Lines: []ordersports.MintOpeningCreditNoteLineRequest{{
			ProductID: productID, BatchID: batchID, Qty: 2, Condition: "expired", UnitTaxablePaise: 5000, GSTRateBps: new(int32(500))}}})
	f.WantStatus(t, "credit the opening bill", minted, http.StatusCreated)
	noteID := hosttest.DecodeInto[ordersports.MintCreditNoteResponse](t, minted.Body).CreditNoteID

	view := func() string {
		res := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/credit-notes/"+noteID, tok, nil)
		f.WantStatus(t, "view the note", res, http.StatusOK)
		return string(res.Body)
	}
	// the returned goods land after the mint: a first read taken before that lacks restocked_at
	hosttest.WaitFor(t, "the returned goods are restocked", func() bool {
		return strings.Contains(view(), `"restocked_at"`)
	})
	seen := view()
	assert.Contains(t, seen, `"number":"INV-1"`)
	issued := f.Printed(t, tok, "credit-note/"+noteID)
	assert.Contains(t, issued, "INV-1")

	saved := f.DoWithHeaders(t, http.MethodPut, "/api/v1/company/document-settings", tok,
		map[string]any{"phone": "9876500009", "signatory_name": "New Signatory", "expected_version": 0},
		map[string]string{"X-Command-Id": uuid.NewString()})
	f.WantStatus(t, "change what the company prints", saved, http.StatusOK)
	moved := f.AuthedJSON(t, http.MethodPatch, "/api/v1/crm/leads/"+customer.ID, tok,
		crmports.UpdateLeadRequest{AddressLine1: hosttest.Ptr("7 New Road"), City: hosttest.Ptr("Mysuru")})
	f.WantStatus(t, "move the customer", moved, http.StatusOK)

	assert.JSONEq(t, seen, view())
	assert.JSONEq(t, issued, f.Printed(t, tok, "credit-note/"+noteID))
}

// An invoice and the scheduled-drug register name the maker of the batch sold, not the product's maker today.
func TestHTTP_InvoiceKeepsTheMaker(t *testing.T) {
	t.Parallel()
	r := hosttest.NewTxRigAt(t, newSourcesFixture(t), "maker")
	f, tok := r.F, r.Tok
	listed := f.AuthedJSON(t, http.MethodGet, "/api/v1/company/drug-schedule-classes", tok, nil)
	var classes companysettingsports.ScheduleClassesDto
	require.NoError(t, json.Unmarshal(listed.Body, &classes))
	require.NotEmpty(t, classes.Items)
	productID := hosttest.InvCreateProduct(t, f, tok, "MAKER-1", map[string]any{"drug_schedule": classes.Items[1].ID}) // Schedule H
	batchID := r.Batch(t, productID, "LOT-M1", 100)
	// a prescription drug sells only to a customer with a drug licence; the rig's stack carries no licence events
	r.Lead = f.LeadFor(t, tok)
	require.NoError(t, ordersadapters.NewCustomerStandingRepository(f.Pool, pg.NewTransactor(f.Pool)).StoreLicences(t.Context(),
		tenancy.ID(hosttest.TenantOfToken(t, tok)), r.Lead, []customerlicence.Licence{{Number: "MH-20B-1", ValidTo: "2030-01-01", Active: true}}, time.Now()))
	o := r.ReadyOrder(t, []ordersports.QuotationLineRequest{hosttest.Line(productID, "MAKER-1")}, []string{batchID})
	invoice := "invoice/" + hosttest.ReadOrder(t, f, tok, o.OrderID).InvoiceID

	renamed := f.AuthedJSON(t, http.MethodPatch, "/api/v1/inventory/products/"+productID, tok,
		invports.UpdateProductRequest{Manufacturer: hosttest.Ptr("Other Labs")})
	f.WantStatus(t, "change the product's maker", renamed, http.StatusOK)

	assert.Contains(t, f.Printed(t, tok, invoice), `"manufacturer":"Acme"`)
	today := hosttest.PurchaseToday()
	report := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/reports/scheduled-drug-sales?from="+today+"&to="+today, tok, nil)
	f.WantStatus(t, "scheduled drug sales", report, http.StatusOK)
	assert.Contains(t, string(report.Body), `"manufacturer":"Acme"`)
}
