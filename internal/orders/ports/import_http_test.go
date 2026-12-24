package ports_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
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

// Both retry routes carry the same orders.customers.import gate as their chunk routes.
func TestOrdersHTTP_RetryRoutesNeedCustomersImport(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/api/v1/orders/customer-accounts/bulk/retry", "/api/v1/orders/opening-receivables/bulk/retry"} {
		if rec := serveImport(t, importClaims(), path, `{}`); rec.Code != http.StatusForbidden {
			t.Errorf("%s without orders.customers.import = %d %s, want 403", path, rec.Code, rec.Body.String())
		}
		if rec := serveImport(t, importClaims(permission.IdentityPermissions.Orders.Customers.Import), path, `{}`); rec.Code != http.StatusBadRequest {
			t.Errorf("%s with orders.customers.import = %d %s, want 400", path, rec.Code, rec.Body.String())
		}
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

// route_registration_test.go — TestArch_ route-conflict gate per ADR 0049.
// Mirror of internal/dispatch/ports/route_registration_test.go.

var errStubNotCalled = errors.New("stub verifier — not exercised by route-registration test")

type stubVerifier struct{}

func (stubVerifier) Verify(string) (*jwt.Claims, error) { return nil, errStubNotCalled }

type stubStampValidator struct{}

func (stubStampValidator) IsFresh(_ context.Context, _, _, _ string) (bool, bool, error) {
	return true, true, nil
}

// TestArch_RouteRegistration_NoConflicts asserts Orders route registration
// completes without a Go 1.22 ServeMux pattern-overlap panic.
func TestArch_RouteRegistration_NoConflicts(t *testing.T) {
	t.Parallel()
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("route registration panicked — Go 1.22 ServeMux pattern conflict.\n panic: %v", r)
		}
	}()
	mux := http.NewServeMux()
	log := slog.New(slog.NewTextHandler(discardWriter{}, nil))
	ports.AddRoutes(mux, log, app.Application{}, stubVerifier{}, stubStampValidator{}, nil, nil)
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/orders/quotations", nil)
	_, pattern := mux.Handler(req)
	if pattern == "" {
		t.Fatal("expected at least one Orders route registered")
	}
}

type discardWriter struct{}

func (discardWriter) Write(p []byte) (int, error) { return len(p), nil }

// Each workbook import (customer_accounts, opening_receivables) is served only once the composition root
// wires it (its readers and budget): an Orders app without it has no such route, so the request is a
// 404 (or the mux's 405), never a nil handler's 500.
func TestRoutes_TheImportsAreServedOnlyWhenWired(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.NewTextHandler(discardWriter{}, nil))
	for _, tc := range []struct {
		name, route string
		wired       app.Commands
	}{
		{"customer_accounts", "/api/v1/orders/customer-accounts/bulk", app.Commands{ImportCustomerAccounts: &command.ImportCustomerAccountsHandler{}}},
		{"opening_receivables", "/api/v1/orders/opening-receivables/bulk", app.Commands{ImportOpeningReceivables: &command.ImportOpeningReceivablesHandler{}}},
	} {
		for _, mode := range []struct {
			name string
			a    app.Application
			want string
		}{
			{"unwired", app.Application{}, ""},
			{"wired", app.Application{Commands: tc.wired}, "POST " + tc.route},
		} {
			mux := http.NewServeMux()
			ports.AddBulkRoutes(mux, log, mode.a, openBudget{}, stubVerifier{}, stubStampValidator{})
			req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, tc.route, nil)
			if _, pattern := mux.Handler(req); pattern != mode.want {
				t.Errorf("%s %s: POST %s matches %q, want %q", tc.name, mode.name, tc.route, pattern, mode.want)
			}
		}
	}
}

// openBudget is the company bulk budget of a test that is not about budgets: every chunk allowed.
type openBudget struct{}

func (openBudget) Allow(string) (bool, time.Duration) { return true, 0 }
