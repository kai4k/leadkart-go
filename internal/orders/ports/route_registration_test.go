// route_registration_test.go — TestArch_ route-conflict gate per ADR 0049.
// Mirror of internal/dispatch/ports/route_registration_test.go.
package ports_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/orders/app"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/ports"
)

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
	ports.AddRoutes(mux, log, app.Application{}, stubVerifier{}, stubStampValidator{})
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
