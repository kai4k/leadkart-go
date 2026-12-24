package ports_test

import (
	"context"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/inventory/app"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/ports"
	"log/slog"
	"net/http"
	"testing"
	"time"
)

// route_registration_test.go — TestArch_ guard against Go 1.22+ ServeMux
// pattern-conflict panics at PR time, BEFORE smoke-test CI.
//
// Mirror of internal/identity/ports/route_registration_test.go per ADR 0049.
// Catches pattern overlaps that would panic at server startup, NOT at
// remote CI smoke time.

type stubVerifier struct{}

//nolint:nilnil // stub-test-double; method body unreachable in this arch test
func (stubVerifier) Verify(string) (*jwt.Claims, error) { return nil, nil }

type stubStampValidator struct{}

func (stubStampValidator) IsFresh(context.Context, string, string, string) (bool, bool, error) {
	return true, true, nil
}

// TestArch_RouteRegistration_NoConflicts wires AddRoutes against a
// fresh ServeMux + fails on any panic from Go's pattern-overlap detector.
// <50ms; joins task test:arch.
func TestArch_RouteRegistration_NoConflicts(t *testing.T) {
	t.Parallel()

	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("route registration panicked — Go 1.22+ ServeMux\n"+
				"detected a pattern overlap. Per ADR 0049 URL-design rule:\n"+
				"  - lookups by non-primary-key use query params (?slug=, ?email=)\n"+
				"    instead of path segments (/by-slug/{slug})\n"+
				"  - tenant-scoped sub-resources use a literal segment after\n"+
				"    {tenantId} (/tenants/{id}/audit/events, not /activity)\n"+
				"Fix the new route, don't relax this gate.\n\n"+
				"panic: %v", r)
		}
	}()

	mux := http.NewServeMux()
	ports.AddRoutes(mux, nil, app.Application{}, stubVerifier{}, stubStampValidator{}, nil, nil)
}

// Each catalogue import (products, batches) is served only once the composition root wires it (its
// commands and budget): an Inventory app without it has no such route, so the request is a 404, never a
// nil handler's 500 (the rule Orders' imports follow).
func TestRoutes_TheImportsAreServedOnlyWhenWired(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, route string
		wired       app.Commands
	}{
		{"products", "/api/v1/inventory/products/bulk", app.Commands{ImportProducts: &command.ImportProductsHandler{}}},
		{"batches", "/api/v1/inventory/batches/bulk", app.Commands{ImportBatches: &command.ImportBatchesHandler{}}},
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
			ports.AddBulkRoutes(mux, slog.New(slog.DiscardHandler), mode.a, openBudget{}, stubVerifier{}, stubStampValidator{})
			req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, tc.route, nil)
			if _, pattern := mux.Handler(req); pattern != mode.want {
				t.Errorf("%s %s: POST %s matches %q, want %q", tc.name, mode.name, tc.route, pattern, mode.want)
			}
		}
	}
}

// The retry of a held row is served with each catalogue import (it takes the inbox's reader to be built).
func TestRoutes_TheRetryIsServedWithItsImport(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	ports.AddBulkRoutes(mux, slog.New(slog.DiscardHandler), app.Application{Commands: app.Commands{ImportProducts: &command.ImportProductsHandler{}, ImportBatches: &command.ImportBatchesHandler{}}},
		openBudget{}, stubVerifier{}, stubStampValidator{})
	for _, p := range []string{"/api/v1/inventory/products/bulk/retry", "/api/v1/inventory/batches/bulk/retry"} {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, p, nil)
		if _, pattern := mux.Handler(req); pattern != "POST "+p {
			t.Errorf("POST %s matches %q", p, pattern)
		}
	}
}

// openBudget is the company bulk budget of a test that is not about budgets: every chunk allowed.
type openBudget struct{}

func (openBudget) Allow(string) (bool, time.Duration) { return true, 0 }
