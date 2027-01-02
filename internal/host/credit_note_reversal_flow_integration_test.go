//go:build integration

// The host boot bounds itself with context.WithTimeout; each request uses t.Context().

package host_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	crmcommand "github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	identityports "github.com/leadkart/leadkart-go/internal/identity/ports"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// A wrong opening-bill note is taken back by a debit note once its goods have left stock again; both records stay,
// and the account charges the customer for the debit note.
func TestHTTP_AReversedCreditNoteIsChargedBackByADebitNote(t *testing.T) {
	t.Parallel()
	r := hosttest.NewTxRigAt(t, newSourcesFixture(t), "reversal")
	f, tok := r.F, r.Tok
	statutory := f.AuthedJSON(t, http.MethodPatch, "/api/v1/tenants/"+r.Tid+"/statutory", tok,
		map[string]any{"gst_number": "27AAPFU0939F1ZV", "pan_number": "AAPFU0939F"})
	f.WantStatus(t, "register the company for GST", statutory, http.StatusOK)
	productID := hosttest.InvCreateProduct(t, f, tok, "REVERSE-1", nil)
	batchID := r.Batch(t, productID, "LOT-RV1", 100)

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
			ProductID: productID, BatchID: batchID, Qty: 2, Condition: "saleable", UnitTaxablePaise: 5000, GSTRateBps: new(int32(500))}}})
	f.WantStatus(t, "credit the opening bill", minted, http.StatusCreated)
	noteID := hosttest.DecodeInto[ordersports.MintCreditNoteResponse](t, minted.Body).CreditNoteID
	read := func(id string) ordersports.CreditNoteDetailDto {
		res := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/credit-notes/"+id, tok, nil)
		f.WantStatus(t, "read the note", res, http.StatusOK)
		return hosttest.DecodeInto[ordersports.CreditNoteDetailDto](t, res.Body)
	}
	hosttest.WaitFor(t, "the returned goods are restocked", func() bool { return !read(noteID).Restock.RestockedAt.IsZero() })

	asked := f.DoWithHeaders(t, http.MethodPost, "/api/v1/orders/credit-notes/"+noteID+"/reversals", tok,
		ordersports.ReverseCreditNoteRequest{Reason: "wrong bill"}, map[string]string{"X-Command-Id": uuid.NewString()})
	f.WantStatus(t, "the company's own staff may not", asked, http.StatusForbidden)
	// SuperAdmin is the platform's role; its holder acts inside a company through an impersonation session.
	platform := permission.IdentityPermissions.Platform
	operator := hosttest.MintOperatorJWTExact(t, f, "", []string{platform.ImpersonationManage, platform.TenantsView}, true)
	opened := f.AuthedJSON(t, http.MethodPost, "/api/v1/platform/impersonation/sessions", operator,
		identityports.CreateImpersonationSessionRequest{TargetTenantID: r.Tid, Reason: "wrong opening bill note", DurationMinutes: 30})
	f.WantStatus(t, "open a session", opened, http.StatusCreated)
	session := hosttest.DecodeInto[identityports.CreateImpersonationSessionResponse](t, opened.Body).AccessToken
	asked = f.DoWithHeaders(t, http.MethodPost, "/api/v1/orders/credit-notes/"+noteID+"/reversals", session,
		ordersports.ReverseCreditNoteRequest{Reason: "wrong bill"}, map[string]string{"X-Command-Id": uuid.NewString()})
	f.WantStatus(t, "reverse the note: the goods leave stock first", asked, http.StatusAccepted)
	hosttest.WaitFor(t, "the debit note is issued", func() bool { return read(noteID).Reversed })

	lead := bill.ID
	account := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/opening-receivables/"+lead, tok, nil)
	f.WantStatus(t, "the bill", account, http.StatusOK)
	customer := hosttest.DecodeInto[struct {
		CustomerLeadID string `json:"customer_lead_id"`
	}](t, account.Body).CustomerLeadID
	res := f.AuthedJSON(t, http.MethodGet, "/api/v1/orders/customers/"+customer+"/statements", tok, nil)
	f.WantStatus(t, "statement", res, http.StatusOK)
	statement := hosttest.DecodeInto[ordersports.CustomerStatementDto](t, res.Body)
	i := slices.IndexFunc(statement.Entries, func(e ordersports.StatementEntryDto) bool { return e.Kind == "debit_note" })
	require.GreaterOrEqual(t, i, 0, "the debit note is on the statement")
	entry := statement.Entries[i]
	assert.Positive(t, entry.DebitPaise)
	assert.Zero(t, entry.CreditPaise)
	assert.Contains(t, entry.Narration, "Debit note on")
	assert.EqualValues(t, 250000, statement.ClosingBalancePaise, "the bill is owed as before the note")
	debit := read(entry.DocumentID)
	assert.Equal(t, noteID, debit.ReversesCreditNoteID)
	assert.Contains(t, f.Printed(t, tok, "credit-note/"+entry.DocumentID), "Debit note")
}
