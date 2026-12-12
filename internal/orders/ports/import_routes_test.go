package ports_test

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/ports"
)

const importTenant = "0190a000-0000-7000-8000-000000000001"

// tokenVerifier answers the claims of the one token it knows.
type tokenVerifier struct{ claims *jwt.Claims }

func (v tokenVerifier) Verify(tok string) (*jwt.Claims, error) {
	if tok != "tok" {
		return nil, errors.New("unknown token")
	}
	return v.claims, nil
}

func importClaims(perms ...string) *jwt.Claims {
	rank := 10
	c := &jwt.Claims{TenantID: importTenant, TenantSlug: "acme", MembershipID: "0190a000-0000-7000-8000-0000000000aa",
		SecurityStamp: "stamp", FamilyID: "0190a000-0000-7000-8000-0000000000f1", Rank: &rank, Permissions: perms}
	c.Subject = "0190a000-0000-7000-8000-0000000000ff"
	return c
}

// serveImport sends body to path on the Orders bulk routes, wired with both Orders kinds, as the token's
// claims; the handlers are empty: a request that reaches one fails its decode first (400), never a command.
func serveImport(t *testing.T, claims *jwt.Claims, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	mux := http.NewServeMux()
	wired := app.Application{Commands: app.Commands{
		ImportCustomerAccounts:   &command.ImportCustomerAccountsHandler{},
		ImportOpeningReceivables: &command.ImportOpeningReceivablesHandler{},
	}}
	ports.AddBulkRoutes(mux, slog.New(slog.NewTextHandler(io.Discard, nil)), wired, openBudget{}, tokenVerifier{claims}, stubStampValidator{})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer tok")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

// The opening_receivables route is gated by orders.customers.import (a customer's balance is the customer
// import's): without it 403, with it the request reaches the chunk's decode (an empty body is 400).
func TestOrdersHTTP_OpeningReceivablesBulkNeedsCustomersImport(t *testing.T) {
	t.Parallel()
	const path = "/api/v1/orders/opening-receivables/bulk"
	if rec := serveImport(t, importClaims(), path, `{}`); rec.Code != http.StatusForbidden {
		t.Fatalf("without orders.customers.import = %d %s, want 403", rec.Code, rec.Body.String())
	}
	rec := serveImport(t, importClaims(permission.IdentityPermissions.Orders.Customers.Import), path, `{}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), bulkimport.ErrCodeInvalidRequest) {
		t.Fatalf("with orders.customers.import = %d %s, want 400 %s", rec.Code, rec.Body.String(), bulkimport.ErrCodeInvalidRequest)
	}
}

// The sheet's one Open bills route is gone: customers' rows are opening_receivables, suppliers' are
// Purchase's. Nothing answers the old path, and the kind's declared route is the new one.
func TestOrdersHTTP_NoOpeningBillsRoute(t *testing.T) {
	t.Parallel()
	rec := serveImport(t, importClaims(permission.IdentityPermissions.Orders.Customers.Import), "/api/v1/orders/opening-bills/bulk", `{}`)
	if rec.Code != http.StatusNotFound && rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST opening-bills/bulk = %d, want 404", rec.Code)
	}
	for _, r := range ports.BulkRoutes() {
		if strings.Contains(r.Path, "opening-bills") {
			t.Fatalf("BulkRoutes still declares %s", r.Path)
		}
	}
}
