// session_policy_arch_test.go — plan D8 (forced password change) and D9
// (impersonation reach): the per-route session policies are declared once, in
// authn's session policy, and these gates prove them against EVERY registered
// route, not against a hand-kept list of routes.
//
// The route list comes from the shared scanner (route_scan_test.go); the
// behaviour comes from serving each scanned route through the real route
// registrations of every module (their AddRoutes over applications with no
// dependencies, except that a route a module serves only once wired is mounted
// wired: a request that passes its gate may fail inside the handler, which only
// means the gate let it through). TestArch_EveryScannedRouteIsMounted proves the
// mux serves every scanned route under its own pattern.
package architecture_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	analyticsapp "github.com/leadkart/leadkart-go/internal/analytics/app"
	analyticsports "github.com/leadkart/leadkart-go/internal/analytics/ports"
	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/httpmw"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	companysettingsapp "github.com/leadkart/leadkart-go/internal/companysettings/app"
	companysettingsports "github.com/leadkart/leadkart-go/internal/companysettings/ports"
	crmapp "github.com/leadkart/leadkart-go/internal/crm/app"
	crmcommand "github.com/leadkart/leadkart-go/internal/crm/app/command"
	crmports "github.com/leadkart/leadkart-go/internal/crm/ports"
	dispatchapp "github.com/leadkart/leadkart-go/internal/dispatch/app"
	dispatchports "github.com/leadkart/leadkart-go/internal/dispatch/ports"
	documentsapp "github.com/leadkart/leadkart-go/internal/documents/app"
	documentsports "github.com/leadkart/leadkart-go/internal/documents/ports"
	exportsapp "github.com/leadkart/leadkart-go/internal/exports/app"
	exportsports "github.com/leadkart/leadkart-go/internal/exports/ports"
	homequery "github.com/leadkart/leadkart-go/internal/home/app/query"
	homeports "github.com/leadkart/leadkart-go/internal/home/ports"
	identityapp "github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	identityports "github.com/leadkart/leadkart-go/internal/identity/ports"
	importsapp "github.com/leadkart/leadkart-go/internal/imports/app"
	importsports "github.com/leadkart/leadkart-go/internal/imports/ports"
	inventoryapp "github.com/leadkart/leadkart-go/internal/inventory/app"
	inventorycommand "github.com/leadkart/leadkart-go/internal/inventory/app/command"
	inventoryports "github.com/leadkart/leadkart-go/internal/inventory/ports"
	notificationsapp "github.com/leadkart/leadkart-go/internal/notifications/app"
	notificationsports "github.com/leadkart/leadkart-go/internal/notifications/ports"
	ordersapp "github.com/leadkart/leadkart-go/internal/orders/app"
	orderscommand "github.com/leadkart/leadkart-go/internal/orders/app/command"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
	peopleapp "github.com/leadkart/leadkart-go/internal/people/app"
	peopleports "github.com/leadkart/leadkart-go/internal/people/ports"
	platformapp "github.com/leadkart/leadkart-go/internal/platform/app"
	platformports "github.com/leadkart/leadkart-go/internal/platform/ports"
	purchaseapp "github.com/leadkart/leadkart-go/internal/purchase/app"
	purchasecommand "github.com/leadkart/leadkart-go/internal/purchase/app/command"
	purchaseports "github.com/leadkart/leadkart-go/internal/purchase/ports"
	searchports "github.com/leadkart/leadkart-go/internal/search/ports"
	tasksapp "github.com/leadkart/leadkart-go/internal/tasks/app"
	tasksports "github.com/leadkart/leadkart-go/internal/tasks/ports"
)

// anonymousAPIRoutes is the PINNED set of /api/v1 routes that never pass through
// the stamp check (no bearer token): credential exchange. They are the only
// routes a must_change_password token is not judged on, because they do not look
// at a token at all.
var anonymousAPIRoutes = []string{
	"GET /api/v1/auth/login/challenges",           // ADR 0093: the sign-in captcha; fetched before there is any credential
	"GET /api/v1/crm/web-forms/{formKey}",         // public enquiry form (PBI-74): the form key names the company
	"GET /api/v1/shared-documents/{shareTokenId}", // public share link: the token in the path is the credential
	"POST /api/v1/auth/login",
	"POST /api/v1/auth/login/companies",
	"POST /api/v1/auth/login/company",
	"POST /api/v1/auth/login/mfa",
	"POST /api/v1/auth/login/mfa/enrolment",
	"POST /api/v1/auth/login/mfa/enrolment/confirmation",
	"POST /api/v1/auth/logout",
	"POST /api/v1/auth/refresh",
	"POST /api/v1/crm/web-forms/{formKey}/enquiries", // public enquiry form (PBI-74)
}

// tokenFake serves one claims set for the bearer "tok".
type tokenFake struct{ claims *jwt.Claims }

func (v tokenFake) Verify(tok string) (*jwt.Claims, error) {
	if tok != "tok" {
		return nil, errors.New("unknown token")
	}
	return v.claims, nil
}

// liveValidator vouches for every stamp and every impersonation session.
type liveValidator struct{}

func (liveValidator) IsFresh(context.Context, string, string, string) (bool, bool, error) {
	return true, true, nil
}

// IsSessionLive makes liveValidator a authn.SessionValidator: every session is live.
func (liveValidator) IsSessionLive(context.Context, string, string, tenancy.ID) (bool, error) {
	return true, nil
}

// allRoutesMux is allRoutesServeMux behind the panic recovery cmd/api serves it with.
func allRoutesMux(verifier authn.Verifier, validator authn.StampValidator) http.Handler {
	return httpmw.Recover(slog.New(slog.NewTextHandler(io.Discard, nil)))(allRoutesServeMux(verifier, validator))
}

// allRoutesServeMux registers every module's routes exactly as cmd/api newServer
// does (same AddRoutes), against applications with no dependencies; a route a
// module serves only once wired is mounted wired.
func allRoutesServeMux(verifier authn.Verifier, validator authn.StampValidator) *http.ServeMux {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	mux := http.NewServeMux()
	identityports.AddRoutes(mux, log, identityapp.Application{}, verifier, validator)
	platformports.AddRoutes(mux, log, platformapp.Application{}, verifier, validator)
	// Inventory serves its workbook imports only when wired (cmd/api): mounted wired, as in production
	inventory := inventoryapp.Application{Commands: inventoryapp.Commands{
		ImportProducts: &inventorycommand.ImportProductsHandler{}, ImportBatches: &inventorycommand.ImportBatchesHandler{}}}
	inventoryports.AddRoutes(mux, log, inventory, verifier, validator, nil, nil)
	// CRM serves its customers import only when wired (cmd/api): mounted wired, as in production
	crm := crmapp.Application{Commands: crmapp.Commands{ImportCustomers: &crmcommand.ImportCustomersHandler{}, ImportLeads: &crmcommand.ImportLeadsHandler{}, ImportFollowUps: &crmcommand.ImportFollowUpsHandler{}}}
	crmports.AddRoutes(mux, log, crm, verifier, validator, nil, nil)
	tasksports.AddRoutes(mux, log, tasksapp.Application{}, verifier, validator)
	dispatchports.AddRoutes(mux, log, dispatchapp.Application{}, verifier, validator, nil, nil)
	// Orders serves its workbook imports only when wired (cmd/api): mounted wired, as in production
	orders := ordersapp.Application{Commands: ordersapp.Commands{
		ImportCustomerAccounts:   &orderscommand.ImportCustomerAccountsHandler{},
		ImportOpeningReceivables: &orderscommand.ImportOpeningReceivablesHandler{}}}
	ordersports.AddRoutes(mux, log, orders, verifier, validator, nil, nil)
	notificationsports.AddRoutes(mux, log, notificationsapp.Application{}, verifier, validator)
	companysettingsports.AddRoutes(mux, log, companysettingsapp.Application{}, verifier, validator)
	peopleports.AddRoutes(mux, log, peopleapp.Application{}, verifier, validator, tablehttp.NewExporter(log, time.Now), exportsports.Requests{})
	analyticsports.AddRoutes(mux, log, analyticsapp.Application{}, verifier, validator, tablehttp.NewExporter(log, time.Now), exportsports.Requests{})
	// Purchase serves its workbook import only when wired (cmd/api): mounted wired, as in production
	purchase := purchaseapp.Application{Now: time.Now, Commands: purchaseapp.Commands{ImportSuppliers: &purchasecommand.ImportSuppliersHandler{}, ImportOpeningPayables: &purchasecommand.ImportOpeningPayablesHandler{}}}
	purchaseports.AddRoutes(mux, log, purchase, verifier, validator, tablehttp.NewExporter(log, time.Now), exportsports.Requests{})
	importsports.AddRoutes(mux, log, importsapp.Application{}, verifier, validator)
	searchports.AddRoutes(mux, log, nil, verifier, validator)
	documentsports.AddRoutes(mux, log, documentsapp.Application{}, verifier, validator)
	exportsports.AddRoutes(mux, log, exportsapp.Application{}, verifier, validator)
	homeports.AddRoutes(mux, log, homequery.SummaryHandler{}, nil, homequery.ApprovalQueueHandler{}, nil, nil, verifier, validator)
	homeports.AddLayoutRoutes(mux, log, homeports.Layouts{}, verifier, validator)
	// The Home serves GET /data-completeness only when wired (cmd/api buildHomeApp): mounted wired, as in production
	dataCompleteness := homequery.NewCompletenessHandler(homequery.CompletenessDeps{Counters: []homequery.CompletenessCounter{noGaps{}}, ToFix: noGaps{}, Company: noGaps{}})
	homeports.AddCompletenessRoutes(mux, log, &dataCompleteness, verifier, validator)
	// the bulk import routes, over the per-company budget (cmd/api newServer, withBulkImports): mounted wired
	identityports.AddBulkRoutes(mux, log, identityapp.Application{}, openBulkBudget{}, verifier, validator)
	identityports.AddEmployeeDocumentRoutes(mux, log, identityapp.EmployeeDocuments{}, verifier, validator)
	inventoryports.AddBulkRoutes(mux, log, inventory, openBulkBudget{}, verifier, validator)
	ordersports.AddBulkRoutes(mux, log, orders, openBulkBudget{}, verifier, validator)
	purchaseports.AddBulkRoutes(mux, log, purchase, openBulkBudget{}, verifier, validator)
	crmports.AddBulkRoutes(mux, log, crm, openBulkBudget{}, verifier, validator)
	platformports.AddUploadRoutes(mux, log, platformapp.Application{}, openBulkBudget{}, verifier, validator)
	return mux
}

// openBulkBudget is the company bulk budget of the gates' mux: every chunk allowed.
type openBulkBudget struct{}

func (openBulkBudget) Allow(string) (bool, time.Duration) { return true, 0 }

// noGaps is a company with no records and nothing to fix: the data completeness read's dependencies, so a
// request that passes its gate is answered (its reads run concurrently, where a nil dependency could not
// be recovered).
type noGaps struct{}

func (noGaps) Counts(context.Context, tenancy.ID) ([]completeness.Total, []completeness.Count, error) {
	return nil, nil, nil
}

func (noGaps) ToFix(context.Context, tenancy.ID) (map[string]int64, error) {
	return map[string]int64{}, nil
}

func (noGaps) CompanyGaps(context.Context, tenancy.ID) ([]completeness.Gap, error) { return nil, nil }

// serveRoute sends one request for a scanned route (wildcards filled with a
// UUID) with the bearer "tok" and returns the response.
func serveRoute(t *testing.T, h http.Handler, reg routeReg) *httptest.ResponseRecorder {
	t.Helper()
	path := scopeWildcardRE.ReplaceAllString(reg.Path, "0190a000-0000-7000-8000-000000000001")
	req := httptest.NewRequestWithContext(t.Context(), reg.Method, path, strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer tok")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// apiRoutes returns every scanned /api/v1 route, failing the test on a scanner
// offence or an implausibly small scan.
func apiRoutes(t *testing.T) []routeReg {
	t.Helper()
	routes, offences := scanAllRoutes(t)
	failOnOffences(t, offences)
	var out []routeReg
	for _, reg := range routes {
		if strings.HasPrefix(reg.Path, "/api/v1/") {
			out = append(out, reg)
		}
	}
	if len(out) < 50 {
		t.Fatalf("scanner found only %d /api/v1 routes: the scan is broken", len(out))
	}
	return out
}

func tenantClaims() *jwt.Claims {
	c := &jwt.Claims{
		TenantID: "0190a000-0000-7000-8000-000000000001", TenantSlug: "acme",
		MembershipID: "0190a000-0000-7000-8000-0000000000aa", SecurityStamp: "stamp",
		FamilyID: "0190a000-0000-7000-8000-0000000000f1",
	}
	c.Subject = "0190a000-0000-7000-8000-0000000000ff"
	return c
}

func isCode(rec *httptest.ResponseRecorder, status int, code string) bool {
	return rec.Code == status && strings.Contains(rec.Body.String(), `"`+code+`"`)
}

// TestArch_MustChangePassword_BlocksEveryRouteButThePinnedAllowlist (plan D8):
// for EVERY registered /api/v1 route, a token carrying must_change_password
//   - is answered 403 password_change_required when the route is authenticated
//     and not on authn.PendingPasswordChangeAllowlist;
//   - reaches the handler on the allowlist (change-password, own capabilities);
//   - is never blocked on the pinned anonymous routes (they do not read a token).
//
// It also pins the anonymous set, asserts every allowlist entry is a registered
// authenticated route, and forbids a route registered with authn.RequireAuth
// alone (it would skip the stamp check, and with it the forced-change check).
//
// Scope: production — every route registered by every module's ports and cmd/api.
//
// arch-test:no-negative-fixture (RED proof: register any route with authn.RequireAuth, or add an entry to the allowlist → this test fails)
func TestArch_MustChangePassword_BlocksEveryRouteButThePinnedAllowlist(t *testing.T) {
	t.Parallel()
	flagged := tenantClaims()
	flagged.MustChangePassword = true
	h := allRoutesMux(tokenFake{flagged}, liveValidator{})

	allow := authn.PendingPasswordChangeAllowlist()
	var anonymous []string
	registered := map[string]bool{}
	for _, reg := range apiRoutes(t) {
		registered[reg.Pattern] = true
		if reg.has(tagBareAuth) {
			t.Errorf("%s:%d %s is registered with authn.RequireAuth alone: it skips the stamp check and so the forced-password-change check; use RequireFreshStamp or a permission gate", reg.File, reg.Line, reg.Pattern)
		}
		rec := serveRoute(t, h, reg)
		blocked := isCode(rec, http.StatusForbidden, "password_change_required")
		switch {
		case reg.firstGate() < 0:
			anonymous = append(anonymous, reg.Pattern)
			if blocked {
				t.Errorf("%s is anonymous but answered password_change_required", reg.Pattern)
			}
		case slices.Contains(allow, reg.Pattern):
			if blocked {
				t.Errorf("%s is on the allowlist but was blocked: %d %s", reg.Pattern, rec.Code, rec.Body.String())
			}
		case !blocked:
			t.Errorf("%s:%d %s: a must_change_password token got %d %s; want 403 password_change_required (every authenticated route not on the allowlist is blocked)", reg.File, reg.Line, reg.Pattern, rec.Code, rec.Body.String())
		}
	}
	slices.Sort(anonymous)
	if !slices.Equal(anonymous, anonymousAPIRoutes) {
		t.Errorf("anonymous /api/v1 routes changed.\n got:  %v\n want: %v\nA route that does not read a token escapes the forced change; adding one is a reviewed decision (anonymousAPIRoutes).", anonymous, anonymousAPIRoutes)
	}
	for _, entry := range allow {
		if !registered[entry] {
			t.Errorf("allowlist entry %q is not a registered route: remove it", entry)
		}
		if slices.Contains(anonymousAPIRoutes, entry) {
			t.Errorf("allowlist entry %q is anonymous: it needs no entry", entry)
		}
	}
}

// TestArch_EveryScannedRouteIsMounted: the session-policy gates above prove
// their rules by serving each scanned route through allRoutesServeMux, so every
// /api/v1 route the scanner finds must resolve on that mux to its own pattern.
// Without this, a route a module registers only once wired (a conditional
// AddRoutes branch) would pass unmounted wherever the gates expect no block (an
// anonymous route, an allowlist entry): the mux's 404 or 405 is not a 403.
//
// Scope: production — every route registered by every module's ports and cmd/api.
//
// arch-test:no-negative-fixture (RED proof: drop the wired Orders app from allRoutesServeMux, so POST /api/v1/orders/customer-accounts/bulk is not registered → this test fails)
func TestArch_EveryScannedRouteIsMounted(t *testing.T) {
	t.Parallel()
	mux := allRoutesServeMux(tokenFake{tenantClaims()}, liveValidator{})
	for _, reg := range apiRoutes(t) {
		path := scopeWildcardRE.ReplaceAllString(reg.Path, "0190a000-0000-7000-8000-000000000001")
		req := httptest.NewRequestWithContext(t.Context(), reg.Method, path, nil)
		if _, pattern := mux.Handler(req); pattern != reg.Pattern {
			t.Errorf("%s:%d %s resolves to %q on the gates' mux: mount it (wired, when its module registers it only once wired) in allRoutesServeMux", reg.File, reg.Line, reg.Pattern, pattern)
		}
	}
}

// impersonationRefusedOutsideThePlatformPlane is the exact list of routes, outside
// /api/v1/platform/, an impersonation token is refused on (plan D9). It restates
// authn.ImpersonationRefusals on purpose: changing the policy is a deliberate edit
// of both, reviewed together.
var impersonationRefusedOutsideThePlatformPlane = []string{
	"DELETE /api/v1/auth/sessions",
	"DELETE /api/v1/auth/sessions/{familyId}",
	"GET /api/v1/auth/me/activity",
	"GET /api/v1/auth/me/mfa",
	"GET /api/v1/auth/me/preferences",
	"GET /api/v1/auth/sessions",
	"GET /api/v1/exports/{id}",
	"GET /api/v1/home/layouts",
	"GET /api/v1/search",
	"PATCH /api/v1/saved-views/{viewId}",
	"POST /api/v1/auth/change-password",
	"POST /api/v1/auth/company-switches",
	"POST /api/v1/home/layout-resets",
	"PUT /api/v1/home/layouts",
	"POST /api/v1/auth/me/mfa/enrolment",
	"POST /api/v1/auth/me/mfa/enrolment/confirmation",
	"POST /api/v1/auth/me/mfa/recovery-codes",
	"POST /api/v1/auth/step-up",
	"POST /api/v1/email-change-requests",
	"POST /api/v1/email-change-requests/{requestId}/approve",
	"POST /api/v1/email-change-requests/{requestId}/cancel",
	"POST /api/v1/email-change-requests/{requestId}/deny",
	"POST /api/v1/marketplace/checkouts",
	"POST /api/v1/marketplace/purchases",
	"POST /api/v1/marketplace/purchases/{purchaseId}/retry",
	"POST /api/v1/orders/approvals/bulk-approve",
	"POST /api/v1/orders/approvals/{approvalId}/approve",
	"POST /api/v1/orders/approvals/{approvalId}/cancel",
	"POST /api/v1/orders/approvals/{approvalId}/reject",
	"POST /api/v1/orders/orders/{orderId}/write-offs",
	"POST /api/v1/orders/orders/{orderId}/write-offs/{writeOffId}/reversals",
	"POST /api/v1/orders/quotations/{quotationId}/discount-approvals",
	"POST /api/v1/permission-requests",
	"POST /api/v1/permission-requests/{requestId}/approve",
	"POST /api/v1/permission-requests/{requestId}/cancel",
	"POST /api/v1/permission-requests/{requestId}/deny",
	"POST /api/v1/saved-views",
	"POST /api/v1/saved-views/{viewId}/archivals",
	"POST /api/v1/tenants",
	"POST /api/v1/tenants/{tenantId}/activate",
	"POST /api/v1/tenants/{tenantId}/suspend",
	"POST /api/v1/users/activations",
	"POST /api/v1/users/{userId}/password-resets",
	"POST /api/v1/users/{userId}/reactivate",
	"PUT /api/v1/auth/me/preferences",
	"PUT /api/v1/saved-view-defaults",
	"PUT /api/v1/users/{userId}/email",
}

// impersonationOpenSelfService are the routes with no permission gate that an
// impersonation token may still reach: the session's own capabilities (the
// front-end renders the session from them) and the two permission-request reads
// (read-only, empty for the synthetic member), and the Home summary (read-only; its
// widgets are gated by the session's own permissions, its approvals are absent for a
// session), and the two email-change-request reads (ADR 0078; read-only: the
// synthetic member has no requests and the credential policy refuses a session, so
// the approver queue is empty), and the notification settings (read-only; the synthetic
// member muted nothing). Every OTHER route that acts on "the caller"
// without a permission gate must be on the refusal list.
var impersonationOpenSelfService = []string{
	"GET /api/v1/analytics/activity-targets",
	"GET /api/v1/analytics/leaderboards",
	"GET /api/v1/analytics/reports/follow-up-compliances",
	"GET /api/v1/analytics/reports/rep-activities",
	"GET /api/v1/analytics/scorecards",
	"GET /api/v1/analytics/scorecards/{membershipId}",
	"GET /api/v1/auth/me/capabilities",
	"GET /api/v1/email-change-requests",
	"GET /api/v1/email-change-requests/{requestId}",
	"GET /api/v1/home/summary",
	"GET /api/v1/notifications",
	"GET /api/v1/notifications/preferences",
	"GET /api/v1/notifications/unread-count",
	"GET /api/v1/people/attendance-corrections",
	"GET /api/v1/people/attendance-corrections/{correctionId}",
	"GET /api/v1/people/attendance-days",
	"GET /api/v1/people/attendance-days/me",
	"GET /api/v1/people/attendance-days/{dayId}",
	"GET /api/v1/people/attendance-month-summaries",
	"GET /api/v1/people/daily-reports",
	"GET /api/v1/people/daily-reports/today",
	"GET /api/v1/people/daily-reports/{dailyReportId}",
	"GET /api/v1/people/leave-balances",
	"GET /api/v1/people/leave-requests",
	"GET /api/v1/people/leave-requests/{requestId}",
	"GET /api/v1/people/leave-types",
	"GET /api/v1/people/month-summary",
	"GET /api/v1/people/reviews",
	"GET /api/v1/people/reviews/{reviewId}",
	"GET /api/v1/people/sign-ins",
	"GET /api/v1/permission-requests",
	"GET /api/v1/permission-requests/{requestId}",
	"GET /api/v1/saved-views",
	"GET /api/v1/tasks/series",
	"GET /api/v1/tasks/series/{seriesId}",
	"GET /api/v1/tasks/work-items",
	"GET /api/v1/tasks/work-items/dashboard",
	"GET /api/v1/tasks/work-items/{workItemId}",
	"GET /api/v1/tasks/work-items/{workItemId}/assignments",
	"GET /api/v1/tasks/work-items/{workItemId}/reviews",
}

// impersonationOpenAuthRoutes are the authenticated /api/v1/auth/ routes an
// impersonation token may reach. Every other authenticated route under that prefix
// is on the refusal list. A route is in exactly one of the two sets: refused (the
// list) or open (here); a new one in neither fails the test, whatever its gate.
var impersonationOpenAuthRoutes = []string{
	"GET /api/v1/auth/me/capabilities",
}

// undecidedAuthRoutes returns the authenticated /api/v1/auth/ patterns that are in
// neither or in both of the two sets. Anonymous routes (login, refresh, ...) read no
// token and are pinned by anonymousAPIRoutes instead.
func undecidedAuthRoutes(patterns []string, refused func(string) bool, open []string) (neither, both []string) {
	for _, pattern := range patterns {
		if _, path, _ := strings.Cut(pattern, " "); !strings.HasPrefix(path, "/api/v1/auth/") {
			continue
		}
		r, o := refused(pattern), slices.Contains(open, pattern)
		switch {
		case !r && !o:
			neither = append(neither, pattern)
		case r && o:
			both = append(both, pattern)
		}
	}
	return neither, both
}

// A future POST /auth/mfa/enroll or /auth/api-keys gated by a permission that
// tenant.admin implies is not a "self-service route with no gate"; it still has to
// be decided. The check is over the pattern list, so a synthetic offender proves it.
func TestUndecidedAuthRoutes_FlagsEveryRouteInNeitherOrBothSets(t *testing.T) {
	t.Parallel()
	patterns := []string{
		"GET /api/v1/auth/me/capabilities",  // open
		"GET /api/v1/auth/sessions",         // refused
		"POST /api/v1/auth/mfa/enroll",      // neither: a new gated route
		"POST /api/v1/auth/api-keys",        // neither
		"GET /api/v1/users",                 // not under /auth/: out of scope
		"POST /api/v1/auth/change-password", // refused AND (wrongly) open below
	}
	open := append(slices.Clone(impersonationOpenAuthRoutes), "POST /api/v1/auth/change-password")
	neither, both := undecidedAuthRoutes(patterns, authn.ImpersonationRefused, open)
	if want := []string{"POST /api/v1/auth/mfa/enroll", "POST /api/v1/auth/api-keys"}; !slices.Equal(neither, want) {
		t.Errorf("neither = %v; want %v", neither, want)
	}
	if want := []string{"POST /api/v1/auth/change-password"}; !slices.Equal(both, want) {
		t.Errorf("both = %v; want %v", both, want)
	}
	if n, b := undecidedAuthRoutes(patterns[:2], authn.ImpersonationRefused, impersonationOpenAuthRoutes); len(n)+len(b) != 0 {
		t.Errorf("decided routes flagged: %v %v", n, b)
	}
}

// TestArch_ImpersonationToken_RefusedExactlyWhereTheListSays (plan D9): for EVERY
// registered /api/v1 route, an impersonation token (a live session carrying
// tenant.admin, i.e. Admin-equivalent authority that would satisfy the permission
// gates)
//   - is answered 403 impersonation_not_allowed on the platform plane and
//     on the pinned list, and only there;
//   - for every authenticated /api/v1/auth/ route, whatever its gate, finds it in
//     exactly one of two pinned sets (refused / open), so a new one must be decided;
//   - is refused on every platform-anchored route, wherever it lives;
//   - is refused on every self-service route (no permission gate) except the
//     pinned open ones, so a new self-service route has to be decided.
//
// The list is also pinned exactly and every entry must be a registered route.
//
// Scope: production — every route registered by every module's ports and cmd/api.
//
// arch-test:no-negative-fixture (RED proof: add a route under authn.RequirePlatform outside /api/v1/platform/, or a self-service route without a decision → this test fails)
func TestArch_ImpersonationToken_RefusedExactlyWhereTheListSays(t *testing.T) {
	t.Parallel()
	imp := tenantClaims()
	imp.Permissions = []string{"tenant.admin"}
	imp.Act = &jwt.ActClaim{Sub: imp.Subject, SessionID: "0190a000-0000-7000-8000-0000000000e1", Reason: "architecture test session"}
	h := allRoutesMux(tokenFake{imp}, liveValidator{})

	if got := authn.ImpersonationRefusals(); !slices.Equal(got, impersonationRefusedOutsideThePlatformPlane) {
		t.Errorf("authn.ImpersonationRefusals changed.\n got:  %v\n want: %v\nChanging what an impersonation session may reach is a reviewed decision: update both lists and the ADR.", got, impersonationRefusedOutsideThePlatformPlane)
	}
	registered := map[string]bool{}
	var authenticatedAuth []string
	for _, reg := range apiRoutes(t) {
		registered[reg.Pattern] = true
		if reg.firstGate() >= 0 {
			authenticatedAuth = append(authenticatedAuth, reg.Pattern)
		}
		want := authn.ImpersonationRefused(reg.Pattern)
		rec := serveRoute(t, h, reg)
		got := isCode(rec, http.StatusForbidden, "impersonation_not_allowed")
		anonymous := reg.firstGate() < 0
		switch {
		case anonymous:
			if got {
				t.Errorf("%s is anonymous but answered impersonation_not_allowed", reg.Pattern)
			}
			continue
		case got != want:
			t.Errorf("%s:%d %s: impersonation token got %d %s; refused = %v, want %v", reg.File, reg.Line, reg.Pattern, rec.Code, rec.Body.String(), got, want)
		}
		if reg.has(tagAnchor) && !want {
			t.Errorf("%s:%d %s is platform-anchored but an impersonation token is not refused on it", reg.File, reg.Line, reg.Pattern)
		}
		if !reg.has(tagAuthz) && !reg.has(tagAnchor) && !want && !slices.Contains(impersonationOpenSelfService, reg.Pattern) {
			t.Errorf("%s:%d %s is a self-service route (no permission gate) an impersonation token may reach: refuse it (authn.impersonationRefusedRoutes) or pin it in impersonationOpenSelfService with a reason", reg.File, reg.Line, reg.Pattern)
		}
	}
	for _, entry := range impersonationRefusedOutsideThePlatformPlane {
		if !registered[entry] {
			t.Errorf("refusal-list entry %q is not a registered route: remove it", entry)
		}
		if _, path, _ := strings.Cut(entry, " "); strings.HasPrefix(path, "/api/v1/platform/") {
			t.Errorf("refusal-list entry %q is under the platform prefix, which is refused as a whole: remove it", entry)
		}
	}
	neither, both := undecidedAuthRoutes(authenticatedAuth, authn.ImpersonationRefused, impersonationOpenAuthRoutes)
	for _, p := range neither {
		t.Errorf("%s is an authenticated /api/v1/auth/ route in neither list: refuse it for a session (authn.impersonationRefusedRoutes) or pin it in impersonationOpenAuthRoutes with a reason", p)
	}
	for _, p := range both {
		t.Errorf("%s is both refused and pinned open: decide once", p)
	}
	for _, entry := range impersonationOpenAuthRoutes {
		if !registered[entry] {
			t.Errorf("impersonationOpenAuthRoutes entry %q is not a registered route: remove it", entry)
		}
	}
	for _, entry := range impersonationOpenSelfService {
		if !registered[entry] {
			t.Errorf("impersonationOpenSelfService entry %q is not a registered route: remove it", entry)
		}
	}
}

// TestArch_NoProductionCodeImportsATestHelperPackage: the *test helper packages
// (identitytest and its siblings) hold fixtures that reach into the database and
// clear security state (identitytest.ClearMustChangePassword); production code
// must never link them. A non-_test.go file imports one only from inside another
// *test helper package.
//
// Scope: production — every non-test file under internal/ and cmd/.
//
// arch-test:no-negative-fixture (RED proof: import internal/identity/identitytest from any production file → this test fails)
func TestArch_NoProductionCodeImportsATestHelperPackage(t *testing.T) {
	t.Parallel()
	root := repoRoot(t)
	var violations []string
	for _, dir := range []string{"internal", "cmd"} {
		walkGoFiles(t, filepath.Join(root, dir), false, func(path string, src []byte) {
			slashed := filepath.ToSlash(path)
			if strings.Contains(slashed, "/testdata/") || isTestHelperDir(filepath.Dir(slashed)) {
				return
			}
			for _, imp := range parseImports(t, path, src) {
				if isTestHelperDir(imp) {
					violations = append(violations, slashed+" imports "+imp)
				}
			}
		})
	}
	for _, v := range violations {
		t.Errorf("production file imports a test helper package: %s", v)
	}
}

// isTestHelperDir reports whether a directory or import path names a *test helper
// package: the last element ends in "test" (identitytest, persontest, pgtest, ...).
func isTestHelperDir(p string) bool {
	return strings.HasSuffix(path.Base(p), "test")
}

func (liveValidator) EndSession(context.Context, string, string) {}

// operationFlagDrift compares one vendor extension across every operation of the
// spec with want ("METHOD /path" -> the value it must carry).
func operationFlagDrift(doc map[string]any, extension string, want map[string]any) []finding {
	var out []finding
	paths, _ := doc["paths"].(map[string]any)
	seen := map[string]bool{}
	for _, op := range specPathsIn(doc) {
		method, p, _ := strings.Cut(op, " ")
		item, _ := paths[p].(map[string]any)
		operation, _ := item[strings.ToLower(method)].(map[string]any)
		seen[op] = true
		if got := operation[extension]; got != want[op] {
			out = append(out, finding{key: op, msg: fmt.Sprintf("%s is %v; the Go policy says %v", extension, got, want[op])})
		}
	}
	for op := range want {
		if !seen[op] {
			out = append(out, finding{key: op, msg: "the operation is missing from api/openapi.yaml, so " + extension + " is not published"})
		}
	}
	return out
}

// TestArch_ImpersonationRefusedRoutesArePublished: x-impersonation-refused: true is on
// exactly the operations an impersonation token is refused on: the authenticated routes
// authn.ImpersonationRefused names (the anonymous ones never read a token). The front-end
// reads the flag instead of copying the list.
//
// Scope: production — every route registered by every module's ports and cmd/api.
func TestArch_ImpersonationRefusedRoutesArePublished(t *testing.T) {
	t.Parallel()
	want := map[string]any{}
	for _, reg := range apiRoutes(t) {
		if reg.firstGate() >= 0 && authn.ImpersonationRefused(reg.Pattern) {
			want[reg.Pattern] = true
		}
	}
	runGate(t, "TestArch_ImpersonationRefusedRoutesArePublished", func(t *testing.T, root, ext string) []finding {
		return operationFlagDrift(fxaSpec(t, root, ext), "x-impersonation-refused", want)
	})
}

// TestArch_TenantScopeReasonRoutesArePublished: x-tenant-scope-reason-param names the path
// parameter of exactly the operations that refuse a platform operator entering another
// company through the URL without X-Tenant-Scope-Reason. Each route is served, once per
// path parameter with a foreign company's id in it, so the flag states what the server does.
//
// Scope: production — every route registered by every module's ports and cmd/api.
func TestArch_TenantScopeReasonRoutesArePublished(t *testing.T) {
	t.Parallel()
	const own, foreign = "0190a000-0000-7000-8000-000000000001", "0190a000-0000-7000-8000-000000000002"
	operator := tenantClaims()
	operator.TenantSlug, operator.IsPlatform, operator.IsSuperUser = authn.PlatformTenantSlug, true, true
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	active := func(context.Context, string) (authn.TenantScopeState, error) { return authn.TenantScopeActive, nil }
	h := httpmw.Recover(quiet)(authn.TenantScope(active, quiet)(allRoutesServeMux(tokenFake{operator}, liveValidator{})))

	want := map[string]any{}
	for _, reg := range apiRoutes(t) {
		for _, wildcard := range scopeWildcardRE.FindAllString(reg.Path, -1) {
			target := scopeWildcardRE.ReplaceAllString(strings.Replace(reg.Path, wildcard, foreign, 1), own)
			req := httptest.NewRequestWithContext(t.Context(), reg.Method, target, strings.NewReader("{}"))
			req.Header.Set("Authorization", "Bearer tok")
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if isCode(rec, http.StatusBadRequest, "tenant_scope_reason_required") {
				want[reg.Pattern] = strings.Trim(wildcard, "{}")
			}
		}
	}
	if len(want) == 0 {
		t.Fatal("no route asked for a scope reason: the probe is broken")
	}
	runGate(t, "TestArch_TenantScopeReasonRoutesArePublished", func(t *testing.T, root, ext string) []finding {
		return operationFlagDrift(fxaSpec(t, root, ext), "x-tenant-scope-reason-param", want)
	})
}
