// route_registration_test.go — TestArch_ route-conflict gate per
// ADR 0049. Mirror of internal/tasks/ports/route_registration_test.go.
package ports_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/dispatch/app"
	"github.com/leadkart/leadkart-go/internal/dispatch/ports"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
)

var errStubNotCalled = errors.New("stub verifier — not exercised by route-registration test")

type stubVerifier struct{}

func (stubVerifier) Verify(string) (*jwt.Claims, error) { return nil, errStubNotCalled }

type stubStampValidator struct{}

func (stubStampValidator) IsFresh(_ context.Context, _, _, _ string) (bool, bool, error) {
	return true, true, nil
}

// TestArch_RouteRegistration_NoConflicts asserts Dispatch route
// registration completes without a Go 1.22 ServeMux pattern-overlap
// panic.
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
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/dispatch/consignment-notes", nil)
	_, pattern := mux.Handler(req)
	if pattern == "" {
		t.Fatal("expected at least one Dispatch route registered")
	}
}

type discardWriter struct{}

func (discardWriter) Write(p []byte) (int, error) { return len(p), nil }
