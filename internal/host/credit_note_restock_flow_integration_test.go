//go:build integration

// The host boot bounds itself with context.WithTimeout; each request uses t.Context().

package host_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	crmcommand "github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// A credit note that takes goods back waits for Inventory, and reads restocked once Inventory answers.
func TestHTTP_CreditNoteReadsRestockedOnceInventoryAnswers(t *testing.T) {
	t.Parallel()
	r := hosttest.NewTxRigAt(t, newSourcesFixture(t), "restock")
	f, tok := r.F, r.Tok
	statutory := f.AuthedJSON(t, http.MethodPatch, "/api/v1/tenants/"+r.Tid+"/statutory", tok,
		map[string]any{"gst_number": "27AAPFU0939F1ZV", "pan_number": "AAPFU0939F"})
	f.WantStatus(t, "register the company for GST", statutory, http.StatusOK)
	productID := hosttest.InvCreateProduct(t, f, tok, "RESTOCK-1", nil)
	batchID := r.Batch(t, productID, "LOT-RS1", 100)

	land := func(path string, body any) bulkimport.Landed {
		res := f.DoWithHeaders(t, http.MethodPost, path, tok, body, map[string]string{"X-Command-Id": uuid.NewString()})
		f.WantStatus(t, path, res, http.StatusOK)
		rows := hosttest.DecodeInto[hosttest.LandedAnswer](t, res.Body).Results
		require.Len(t, rows, 1)
		hosttest.WantLanded(t, path, rows[0])
		return rows[0]
	}
	land("/api/v1/crm/customers/bulk", bulkimport.LandingRequest[crmcommand.ImportCustomerRow]{
		ImportID: uuid.New(), FileName: "c.xlsx", LastChunk: true, Rows: []crmcommand.ImportCustomerRow{{
			Key: "C1", Name: "Sharma Medicals", Phone: "9876500012", AddressLine1: "1 Old Road", City: "Pune", State: "Maharashtra", Pincode: "411001"}}})
	land("/api/v1/orders/customer-accounts/bulk", bulkimport.LandingRequest[orderscommand.ImportCustomerAccountRow]{
		ImportID: uuid.New(), FileName: "c.xlsx", LastChunk: true, Rows: []orderscommand.ImportCustomerAccountRow{{Key: "C1", CreditLimit: "50000", TermsDays: "30"}}})
	bill := land("/api/v1/orders/opening-receivables/bulk", bulkimport.LandingRequest[orderscommand.ImportOpeningReceivableRow]{
		ImportID: uuid.New(), FileName: "c.xlsx", LastChunk: true, Rows: []orderscommand.ImportOpeningReceivableRow{{
			Key: "C1|OLD-7", PartyKey: "C1", BillNumber: "OLD-7", BillDate: "2026-04-10", BillAmount: "3000", OpenAmount: "2500"}}})
	minted := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/opening-receivables/"+bill.ID+"/credit-notes", tok,
		ordersports.MintOpeningCreditNoteRequest{Reason: "expired stock", Lines: []ordersports.MintOpeningCreditNoteLineRequest{{
			ProductID: productID, BatchID: batchID, Qty: 2, Condition: "expired", UnitTaxablePaise: 5000, GSTRateBps: new(int32(500))}}})
	f.WantStatus(t, "credit the opening bill", minted, http.StatusCreated)
	noteID := hosttest.DecodeInto[ordersports.MintCreditNoteResponse](t, minted.Body).CreditNoteID

	hosttest.WaitFor(t, "the returned goods are restocked", func() bool {
		res := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/credit-notes/"+noteID, tok, nil)
		require.Equal(t, http.StatusOK, res.Status, string(res.Body))
		got := hosttest.DecodeInto[ordersports.CreditNoteDetailDto](t, res.Body).Restock
		require.NotNil(t, got, "the note takes goods back")
		return !got.RestockedAt.IsZero() && !got.Stalled
	})
	// nothing is waited for any more, so there is nothing to try again
	again := f.DoWithHeaders(t, http.MethodPost, "/api/v1/orders/credit-notes/"+noteID+"/restocks/retry", tok, nil, map[string]string{"X-Command-Id": uuid.NewString()})
	f.WantStatus(t, "try again after the goods arrived", again, http.StatusConflict)
}
