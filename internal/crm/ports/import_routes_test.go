package ports_test

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/crm/app"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/ports"
)

// openBudget is the company bulk budget of a test that is not about budgets: every chunk allowed.
type openBudget struct{}

func (openBudget) Allow(string) (bool, time.Duration) { return true, 0 }

// The customers import is served only once the composition root wires it: a CRM app without it has no such
// route, so the request is a 404, never a nil handler's 500.
func TestCrmHTTP_CustomersBulkIsServedOnlyWhenWired(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, route := range []string{"/api/v1/crm/customers/bulk", "/api/v1/crm/customers/bulk/retry"} {
		for _, mode := range []struct {
			name string
			a    app.Application
			want string
		}{
			{"unwired", app.Application{}, ""},
			{"wired", app.Application{Commands: app.Commands{ImportCustomers: &command.ImportCustomersHandler{}}}, "POST " + route},
		} {
			mux := http.NewServeMux()
			ports.AddBulkRoutes(mux, log, mode.a, openBudget{}, stubVerifier{}, stubStampValidator{})
			req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, route, nil)
			if _, pattern := mux.Handler(req); pattern != mode.want {
				t.Errorf("%s: POST %s matches %q, want %q", mode.name, route, pattern, mode.want)
			}
		}
	}
}

// The route is behind the crm.customers.import permission gate: a request without a verified token never
// reaches the command.
func TestCrmHTTP_CustomersBulkNeedsCustomersImport(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	mux := http.NewServeMux()
	ports.AddBulkRoutes(mux, log, app.Application{Commands: app.Commands{ImportCustomers: &command.ImportCustomersHandler{}}},
		openBudget{}, stubVerifier{}, stubStampValidator{})
	for _, route := range []string{"/api/v1/crm/customers/bulk", "/api/v1/crm/customers/bulk/retry"} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, route, nil)
		req.Header.Set("Authorization", "Bearer not-a-token")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized && rec.Code != http.StatusForbidden {
			t.Errorf("POST %s without the permission answered %d, want 401 or 403", route, rec.Code)
		}
	}
}
