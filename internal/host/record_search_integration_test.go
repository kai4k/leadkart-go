//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

// Global record search through the real ServeMux: every module's list search, its permission gate and
// its lead scope.

package host_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
	purchaseports "github.com/leadkart/leadkart-go/internal/purchase/ports"
)

func TestE2E_RecordSearch_FindsEachKindAndRespectsScope(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "search")
	tok := owner.AccessToken

	get := func(path string, out any) {
		t.Helper()
		r := f.AuthedJSON(t, http.MethodGet, path, tok, nil)
		if r.Status != http.StatusOK || json.Unmarshal(r.Body, out) != nil {
			t.Fatalf("GET %s: %d %s", path, r.Status, r.Body)
		}
	}
	supplier := f.AuthedJSON(t, http.MethodPost, hosttest.PurchaseBase+"/suppliers", tok, purchaseports.SupplierRequest{
		Name: hosttest.Ptr("Sun Remedies"), Kind: hosttest.Ptr("manufacturer"), GSTIN: hosttest.Ptr("27AAAPL1234C1Z5"),
		PaymentTermsDays: hosttest.IntPtr(30), DrugLicence: hosttest.Ptr("MH-21B-12345"), MfgLicence: hosttest.Ptr("MFG/MH/77")})
	if supplier.Status != http.StatusCreated {
		t.Fatalf("create supplier: %d %s", supplier.Status, supplier.Body)
	}
	hosttest.InvProductWithBatch(t, f, tok, "SRCH1")
	orderPath := hosttest.OrdersInvoicedOrder(t, f, tok)
	var order ordersports.OrderDto
	get(orderPath, &order)
	var invoice ordersports.InvoiceDto
	get(orderPath+"/invoice", &invoice)
	var quotes ordersports.ListQuotationsResponse
	get("/api/v1/orders/quotations", &quotes)
	var lead struct {
		ContactName string `json:"contact_name"`
		Phone       string `json:"phone_e164"`
	}
	get("/api/v1/crm/leads/"+order.CustomerLeadID, &lead)
	_, second := f.QuoteAndOrder(t, tok, order.CustomerLeadID)
	hosttest.ClearedChequeOn(t, f, tok, order.CustomerLeadID, second, 25000)
	var cheques struct {
		Items []struct {
			Number string `json:"number"`
		} `json:"items"`
	}
	get("/api/v1/orders/cheques", &cheques)

	// search answers the hit titles of each kind; the query is retried until want is among kind's, since
	// a kind slower than its budget is left out of one answer.
	finds := func(token, q, kind, want string) {
		t.Helper()
		hosttest.WaitFor(t, "search "+q+" finds "+kind+" "+want, func() bool {
			return slices.Contains(recordTitles(t, f, token, q)[kind], want)
		})
	}
	finds(tok, lead.ContactName, "leads", lead.ContactName)
	finds(tok, strings.TrimPrefix(lead.Phone, "+91"), "leads", lead.ContactName)
	finds(tok, strings.TrimPrefix(lead.Phone, "+91"), "customers", order.CustomerName)
	finds(tok, order.NumberDisplay, "orders", order.NumberDisplay)
	finds(tok, quotes.Items[0].NumberDisplay, "quotations", quotes.Items[0].NumberDisplay)
	finds(tok, invoice.NumberDisplay, "invoices", invoice.NumberDisplay)
	finds(tok, "SRCH1", "products", "Product SRCH1")
	finds(tok, "B-SRCH1", "batches", "B-SRCH1")
	finds(tok, "Sun Rem", "suppliers", "Sun Remedies")
	finds(tok, cheques.Items[0].Number, "cheques", cheques.Items[0].Number)

	// A sales executive sees their own lead and not the owner's, and no kind outside their permissions.
	rep := f.CreateMember(t, owner, "rep")
	f.AssignRole(t, tok, rep.MembershipID, f.RoleIDByName(t, tok, role.SystemRoles.Tenant.SalesExecutive))
	repTok := f.LoginToken(t, rep.Email, rep.Password)
	f.SeedLeadAssignedTo(t, owner.TenantID, rep.MembershipID)
	finds(repTok, lead.ContactName, "leads", lead.ContactName)
	seen := recordTitles(t, f, repTok, lead.ContactName)
	if n := len(seen["leads"]); n != 1 {
		t.Errorf("rep sees %d leads named %q, want their own one", n, lead.ContactName)
	}
	if len(seen["customers"]) != 0 || len(seen["orders"]) != 0 {
		t.Errorf("rep sees records outside their scope: %v", seen)
	}
	if got := recordTitles(t, f, repTok, "Sun Rem"); len(got["suppliers"]) != 0 {
		t.Errorf("rep sees suppliers: %v", got)
	}

	// Refusals.
	nobody := f.CreateMember(t, owner, "nobody")
	for name, c := range map[string]struct {
		tok, query, code string
		status           int
	}{
		"short":         {tok, "q=a", "search_query_too_short", http.StatusBadRequest},
		"limit":         {tok, "q=ab&limit=11", "invalid_page_size", http.StatusBadRequest},
		"no kind":       {f.LoginToken(t, nobody.Email, nobody.Password), "q=ab", "forbidden", http.StatusForbidden},
		"operator":      {hosttest.MintOperatorJWT(t, f, uuid.NewString(), nil, true), "q=ab", "company_scope_required", http.StatusForbidden},
		"not signed in": {"", "q=ab", "", http.StatusUnauthorized},
	} {
		r := f.AuthedJSON(t, http.MethodGet, "/api/v1/search/records?"+c.query, c.tok, nil)
		if r.Status != c.status || (c.code != "" && hosttest.ErrorCode(t, r.Body) != c.code) {
			t.Errorf("%s: %d %s, want %d %s", name, r.Status, r.Body, c.status, c.code)
		}
	}
}

func recordTitles(t *testing.T, f hosttest.HTTPFixture, tok, q string) map[string][]string {
	t.Helper()
	r := f.AuthedJSON(t, http.MethodGet, "/api/v1/search/records?q="+url.QueryEscape(q), tok, nil)
	var answer struct {
		Groups []struct {
			Kind string `json:"kind"`
			Hits []struct {
				Title string `json:"title"`
			} `json:"hits"`
		} `json:"groups"`
	}
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &answer) != nil {
		t.Fatalf("search %q: %d %s", q, r.Status, r.Body)
	}
	out := map[string][]string{}
	for _, g := range answer.Groups {
		for _, h := range g.Hits {
			out[g.Kind] = append(out[g.Kind], h.Title)
		}
	}
	return out
}
