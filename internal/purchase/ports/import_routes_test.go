package ports_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/purchase/app"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/ports"
)

type stubVerifier struct{}

func (stubVerifier) Verify(string) (*jwt.Claims, error) { return &jwt.Claims{}, nil }

type stubStampValidator struct{}

func (stubStampValidator) IsFresh(context.Context, string, string, string) (bool, bool, error) {
	return true, true, nil
}

// The supplier import is served only once the composition root wires it (its ledger and budget): a
// Purchase app without it has no such route, so the request is a 404, never a nil handler's 500 (the
// rule every per-row kind follows).
func TestRoutes_TheSupplierImportIsServedOnlyWhenWired(t *testing.T) {
	t.Parallel()
	const route = "/api/v1/purchase/suppliers/bulk"
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, mode := range []struct {
		name string
		a    app.Application
		want string
	}{
		{"unwired", app.Application{}, ""},
		{"wired", app.Application{Commands: app.Commands{ImportSuppliers: &command.ImportSuppliersHandler{}}}, "POST " + route},
	} {
		mux := http.NewServeMux()
		ports.AddRoutes(mux, log, mode.a, stubVerifier{}, stubStampValidator{})
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, route, nil)
		if _, pattern := mux.Handler(req); pattern != mode.want {
			t.Errorf("%s: POST %s matches %q, want %q", mode.name, route, pattern, mode.want)
		}
	}
}
