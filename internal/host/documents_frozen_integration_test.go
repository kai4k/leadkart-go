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
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	companysettingsports "github.com/leadkart/leadkart-go/internal/companysettings/ports"
	crmcommand "github.com/leadkart/leadkart-go/internal/crm/app/command"
	crmports "github.com/leadkart/leadkart-go/internal/crm/ports"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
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
			ProductID: productID, BatchID: batchID, Qty: 2, Condition: "expired", UnitTaxablePaise: 5000}}})
	f.WantStatus(t, "credit the opening bill", minted, http.StatusCreated)
	noteID := hosttest.DecodeInto[ordersports.MintCreditNoteResponse](t, minted.Body).CreditNoteID

	view := func() string {
		res := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/credit-notes/"+noteID, tok, nil)
		f.WantStatus(t, "view the note", res, http.StatusOK)
		return string(res.Body)
	}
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
