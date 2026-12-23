// route_registration_test.go — TestArch_ guard against Go 1.22+ ServeMux
// pattern-conflict panics at PR time, BEFORE smoke-test CI.
//
// Mirror of internal/identity/ports/route_registration_test.go per ADR 0049.
// Catches pattern overlaps that would panic at server startup, NOT at
// remote CI smoke time.
package ports_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/imports/app"
	"github.com/leadkart/leadkart-go/internal/imports/ports"
)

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
	ports.AddRoutes(mux, nil, app.Application{}, stubVerifier{}, stubStampValidator{})
}

// TestImportsHTTP_NoRetryRoute: retrying a held row is its owning module's route (design 2026-12-12
// §4.2.3), so the inbox serves no .../retry and the edit is the one write on the row's own path.
func TestImportsHTTP_NoRetryRoute(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	ports.AddRoutes(mux, nil, app.Application{}, stubVerifier{}, stubStampValidator{})
	const row = "/api/v1/imports/inbox/0190d000-0000-7000-8000-000000000009"
	for _, tc := range []struct{ method, path string }{{http.MethodPost, row + "/retry"}, {http.MethodPut, row + "/retry"}} {
		req := httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, nil)
		if _, pattern := mux.Handler(req); pattern != "" {
			t.Errorf("%s %s is served by %q, want no route", tc.method, tc.path, pattern)
		}
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPatch, row, nil)
	if _, pattern := mux.Handler(req); pattern != "PATCH /api/v1/imports/inbox/{rowId}" {
		t.Errorf("PATCH row is served by %q, want the edit route", pattern)
	}
}
