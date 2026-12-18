package ports_test

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	jwtv5 "github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/crm/app"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/ports"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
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

// repVerifier is a rep's token: the lead rights of a salesperson and none of the importer's.
type repVerifier struct{}

func (repVerifier) Verify(string) (*jwt.Claims, error) {
	p := permission.IdentityPermissions.Crm.Leads
	return &jwt.Claims{RegisteredClaims: jwtv5.RegisteredClaims{Subject: uuid.NewString()}, SecurityStamp: "stamp", FamilyID: "family",
		MembershipID: uuid.NewString(), TenantID: uuid.NewString(), TenantSlug: "acme",
		Permissions: []string{p.Read, p.Manage, permission.IdentityPermissions.Crm.Customers.Import}}, nil
}

// The leads and follow-ups imports are served only once wired, and only to crm.leads.import: a rep, whatever else
// they may do with leads, is 403 on all four routes, and an unauthenticated caller is 401.
func TestCrmHTTP_LeadsAndFollowUpsBulkAreWiredAndGatedOnLeadsImport(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	wired := app.Application{Commands: app.Commands{ImportLeads: &command.ImportLeadsHandler{}, ImportFollowUps: &command.ImportFollowUpsHandler{}}}
	routes := []string{"/api/v1/crm/leads/bulk", "/api/v1/crm/leads/bulk/retry", "/api/v1/crm/follow-ups/bulk", "/api/v1/crm/follow-ups/bulk/retry"}
	unwired := http.NewServeMux()
	ports.AddBulkRoutes(unwired, log, app.Application{}, openBudget{}, stubVerifier{}, stubStampValidator{})
	asRep := http.NewServeMux()
	ports.AddBulkRoutes(asRep, log, wired, openBudget{}, repVerifier{}, stubStampValidator{})
	anon := http.NewServeMux()
	ports.AddBulkRoutes(anon, log, wired, openBudget{}, stubVerifier{}, stubStampValidator{})
	for _, route := range routes {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, route, nil)
		if _, pattern := unwired.Handler(req); pattern != "" {
			t.Errorf("unwired: POST %s matches %q", route, pattern)
		}
		if _, pattern := asRep.Handler(req); pattern != "POST "+route {
			t.Errorf("wired: POST %s matches %q", route, pattern)
		}
		for name, c := range map[string]struct {
			mux  *http.ServeMux
			want int
		}{"a rep": {asRep, http.StatusForbidden}, "a bad token": {anon, http.StatusUnauthorized}} {
			r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, route, nil)
			r.Header.Set("Authorization", "Bearer x")
			rec := httptest.NewRecorder()
			c.mux.ServeHTTP(rec, r)
			if rec.Code != c.want {
				t.Errorf("%s on POST %s: %d, want %d", name, route, rec.Code, c.want)
			}
		}
	}
}
