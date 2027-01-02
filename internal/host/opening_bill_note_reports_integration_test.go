//go:build integration

// The host boot bounds itself with context.WithTimeout; each request uses t.Context().

package host_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	crmcommand "github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// A credit note against an imported opening bill reverses tax like any other: it is in the sales register,
// both GST returns and the sales lines.
func TestHTTP_OpeningBillNoteIsInTheReports(t *testing.T) {
	t.Parallel()
	r := hosttest.NewTxRigAt(t, newSourcesFixture(t), "opening-rep")
	f, tok := r.F, r.Tok
	statutory := f.AuthedJSON(t, http.MethodPatch, "/api/v1/tenants/"+r.Tid+"/statutory", tok,
		map[string]any{"gst_number": "27AAPFU0939F1ZV", "pan_number": "AAPFU0939F"})
	f.WantStatus(t, "register the company for GST", statutory, http.StatusOK)
	productID := hosttest.InvCreateProduct(t, f, tok, "OPENREP-1", nil)
	batchID := r.Batch(t, productID, "LOT-OR1", 100)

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
	// a return types its value and rate from the old books: it takes the approving authority, not only order management
	manager := f.CreateMember(t, hosttest.RegisteredTenant{TenantID: r.Tid, AccessToken: tok, MembershipID: r.Actor.String()}, "salesmanager")
	f.AssignRole(t, tok, manager.MembershipID, f.RoleIDByName(t, tok, role.SystemRoles.Tenant.SalesManager))
	refused := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/opening-receivables/"+bill.ID+"/credit-notes",
		f.LoginToken(t, manager.Email, manager.Password),
		ordersports.MintOpeningCreditNoteRequest{Reason: "expired stock", Lines: []ordersports.MintOpeningCreditNoteLineRequest{{
			ProductID: productID, BatchID: batchID, Qty: 2, Condition: "expired", UnitTaxablePaise: 5000, GSTRateBps: new(int32(500))}}})
	f.WantStatus(t, "a sales manager credits the opening bill", refused, http.StatusForbidden)
	minted := f.AuthedJSON(t, http.MethodPost, "/api/v1/orders/opening-receivables/"+bill.ID+"/credit-notes", tok,
		ordersports.MintOpeningCreditNoteRequest{Reason: "expired stock", Lines: []ordersports.MintOpeningCreditNoteLineRequest{{
			ProductID: productID, BatchID: batchID, Qty: 2, Condition: "expired", UnitTaxablePaise: 5000, GSTRateBps: new(int32(500))}}})
	f.WantStatus(t, "credit the opening bill", minted, http.StatusCreated)
	number := hosttest.DecodeInto[ordersports.MintCreditNoteResponse](t, minted.Body).NumberDisplay

	today := hosttest.PurchaseToday()
	read := func(report, query string) string {
		res := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/reports/"+report+"?"+query, tok, nil)
		f.WantStatus(t, report, res, http.StatusOK)
		return string(res.Body)
	}
	period := "from=" + today + "&to=" + today
	assert.Contains(t, read("sales-registers", period), number, "sales register")
	assert.Contains(t, read("sales-lines", period), number, "sales lines")
	first := hosttest.PurchaseDay().AddDate(0, 0, 1-hosttest.PurchaseDay().Day())
	month := "from=" + first.Format(time.DateOnly) + "&to=" + first.AddDate(0, 1, -1).Format(time.DateOnly)
	gstr1 := read("gstr-1-returns", month)
	// an unregistered intra-state note nets into B2CS: the only document of the period is this one
	assert.Contains(t, gstr1, `-10000`, "GSTR-1 tax lines")
	assert.Contains(t, read("gstr-3b-returns", month), `-10000`, "GSTR-3B outward supplies")
}
