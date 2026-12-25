// server.go — the public HTTP handler tree (Mat Ryer 2024 NewServer): route registration only; the
// modules arrive built (wire_*.go).

package host

import (
	"context"
	analyticsapp "github.com/leadkart/leadkart-go/internal/analytics/app"
	analyticsports "github.com/leadkart/leadkart-go/internal/analytics/ports"
	"log/slog"
	"net/http"
	"time"

	"go.opentelemetry.io/otel/metric"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/bulkimporthttp"
	"github.com/leadkart/leadkart-go/internal/common/openapi"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/host/listregistry"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/ports"

	inventoryapp "github.com/leadkart/leadkart-go/internal/inventory/app"
	inventoryports "github.com/leadkart/leadkart-go/internal/inventory/ports"

	platformapp "github.com/leadkart/leadkart-go/internal/platform/app"
	platformports "github.com/leadkart/leadkart-go/internal/platform/ports"

	crmapp "github.com/leadkart/leadkart-go/internal/crm/app"
	crmports "github.com/leadkart/leadkart-go/internal/crm/ports"

	tasksapp "github.com/leadkart/leadkart-go/internal/tasks/app"
	tasksports "github.com/leadkart/leadkart-go/internal/tasks/ports"

	companysettingsapp "github.com/leadkart/leadkart-go/internal/companysettings/app"
	companysettingsports "github.com/leadkart/leadkart-go/internal/companysettings/ports"
	dispatchapp "github.com/leadkart/leadkart-go/internal/dispatch/app"
	dispatchports "github.com/leadkart/leadkart-go/internal/dispatch/ports"
	documentsapp "github.com/leadkart/leadkart-go/internal/documents/app"
	documentsports "github.com/leadkart/leadkart-go/internal/documents/ports"
	exportsapp "github.com/leadkart/leadkart-go/internal/exports/app"
	exportsports "github.com/leadkart/leadkart-go/internal/exports/ports"
	homeports "github.com/leadkart/leadkart-go/internal/home/ports"
	importsapp "github.com/leadkart/leadkart-go/internal/imports/app"
	importsports "github.com/leadkart/leadkart-go/internal/imports/ports"
	purchaseapp "github.com/leadkart/leadkart-go/internal/purchase/app"
	purchaseports "github.com/leadkart/leadkart-go/internal/purchase/ports"

	ordersapp "github.com/leadkart/leadkart-go/internal/orders/app"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"

	searchports "github.com/leadkart/leadkart-go/internal/search/ports"

	peopleapp "github.com/leadkart/leadkart-go/internal/people/app"
	peopleports "github.com/leadkart/leadkart-go/internal/people/ports"

	notificationsapp "github.com/leadkart/leadkart-go/internal/notifications/app"
	notificationsports "github.com/leadkart/leadkart-go/internal/notifications/ports"
)

// NewServer builds the public HTTP handler tree per Mat Ryer 2024.
//
// Carries business endpoints ONLY. Probes (/alive, /ready, /health) +
// pprof live on the admin listener (see [obs.NewAdminServer]).
//
// All dependencies arrive pre-built — main() owns wiring, this owns
// route registration. Tests construct identityApp with fakes + pass
// it directly.
//
// verifier + validator gate authenticated routes. Both must be non-nil
// for the auth-route block to register; the test that only asserts
// probe-route absence on the public mux passes (nil, nil).
func NewServer(
	log *slog.Logger,
	identityApp app.Application,
	platformApp platformapp.Application,
	inventoryAppInstance inventoryapp.Application,
	crmApp crmapp.Application,
	tasksApp tasksapp.Application,
	dispatchApp dispatchapp.Application,
	ordersApp ordersapp.Application,
	notificationsApp notificationsapp.Application,
	companySettingsApp companysettingsapp.Application,
	verifier authn.Verifier,
	validator authn.StampValidator,
	opts ...ServerOption,
) http.Handler {
	var cfg serverConfig
	for _, o := range opts {
		o(&cfg)
	}
	// Every registered list spec is sealed before a route is registered: a list handler parses only
	// through its sealed instance (ADR 0089 §4). A registry that cannot seal (a key registered twice, a
	// ListSpecs answering a new spec on each call, a spec sealed outside the registry) is a programming
	// error, refused like a conflicting mux pattern: every test that builds the server meets it first
	// (TestPublicServer_RefusesARegistryThatCannotSeal).
	if err := listregistry.Seal(); err != nil {
		panic("list registry: " + err.Error())
	}
	mux := http.NewServeMux()
	addRootHelpers(mux)
	ports.AddRoutes(mux, log, identityApp, verifier, validator)
	platformports.AddRoutes(mux, log, platformApp, verifier, validator)
	exporter := tablehttp.NewExporter(log, time.Now)
	// production always serves exports; a test tree without them registers the asks and never calls them
	var asks exportsports.Requests
	if cfg.exports != nil {
		asks.Handler = cfg.exports.Commands.RequestExport
	}
	inventoryports.AddRoutes(mux, log, inventoryAppInstance, verifier, validator, exporter, asks)
	crmports.AddRoutes(mux, log, crmApp, verifier, validator, exporter, asks)
	tasksports.AddRoutes(mux, log, tasksApp, verifier, validator)
	dispatchports.AddRoutes(mux, log, dispatchApp, verifier, validator, exporter, asks)
	notificationsports.AddRoutes(mux, log, notificationsApp, verifier, validator)
	companysettingsports.AddRoutes(mux, log, companySettingsApp, verifier, validator)
	ordersports.AddRoutes(mux, log, ordersApp, verifier, validator, exporter, asks)
	if cfg.documents != nil {
		documentsports.AddRoutes(mux, log, *cfg.documents, verifier, validator)
	}
	if cfg.employeeDocuments != nil {
		ports.AddEmployeeDocumentRoutes(mux, log, *cfg.employeeDocuments, verifier, validator)
	}
	if cfg.exports != nil {
		exportsports.AddRoutes(mux, log, *cfg.exports, verifier, validator)
	}
	if cfg.purchase != nil {
		purchaseports.AddRoutes(mux, log, *cfg.purchase, verifier, validator, exporter, asks)
	}
	if cfg.analytics != nil {
		analyticsports.AddRoutes(mux, log, *cfg.analytics, verifier, validator, exporter, asks)
	}
	if cfg.people != nil {
		peopleports.AddRoutes(mux, log, *cfg.people, verifier, validator, exporter, asks)
	}
	if cfg.imports != nil {
		importsports.AddRoutes(mux, log, *cfg.imports, verifier, validator)
	}
	if cfg.bulkBudget != nil && verifier != nil {
		// the bulk import routes (design 2026-12-12 §4.9): each module registers its own, over the
		// per-company budget its ports spend; bulkRoutes composes the same modules' BulkRoutes
		ports.AddBulkRoutes(mux, log, identityApp, cfg.bulkBudget, verifier, validator)
		inventoryports.AddBulkRoutes(mux, log, inventoryAppInstance, cfg.bulkBudget, verifier, validator)
		ordersports.AddBulkRoutes(mux, log, ordersApp, cfg.bulkBudget, verifier, validator)
		crmports.AddBulkRoutes(mux, log, crmApp, cfg.bulkBudget, verifier, validator)
		platformports.AddUploadRoutes(mux, log, platformApp, cfg.bulkBudget, verifier, validator)
		if cfg.purchase != nil {
			purchaseports.AddBulkRoutes(mux, log, *cfg.purchase, cfg.bulkBudget, verifier, validator)
		}
	}
	if cfg.home != nil {
		homeports.AddRoutes(mux, log, cfg.home.Summary, cfg.home.Team, cfg.home.Approvals, homeTargetReach, homeCallerAuthority, verifier, validator)
		homeports.AddLayoutRoutes(mux, log, cfg.home.Layouts, verifier, validator)
		homeports.AddCompletenessRoutes(mux, log, cfg.home.Completeness, verifier, validator)
	}
	searchports.AddRoutes(mux, log, recordSearchGroups(crmApp, ordersApp, inventoryAppInstance, cfg.purchase), verifier, validator)
	if cfg.routes != nil {
		cfg.routes.index(mux)
	}
	// ADR 0087: every write a route answers leaves one row, whatever registered the route: the write
	// audit wraps the whole mux, inside the operator scope (which says whether a write entered a
	// foreign company, and with what reason). Without [withAudit] (test trees) the records are dropped.
	writes, now := cfg.writes, cfg.now
	if writes == nil {
		writes, now = func(context.Context, authn.WriteRecord) {}, time.Now
	}
	audited := authn.AuditWrites(writes, now)(mux)
	if verifier == nil {
		return audited
	}
	// ADR 0039 per-request scope selection (ADR 0068 D7): the single place
	// X-Tenant-Id is read, wrapping the whole mux.
	// Every actor knows LeadKart's own tenant id, read from the database (G2p).
	// Every read an operator runs in a company that is not theirs is recorded (ADR 0076 P4); its writes
	// are the write audit's one row each (ADR 0087).
	var scopeOpts []authn.TenantScopeOption
	if cfg.scopeAccess != nil {
		scopeOpts = append(scopeOpts, authn.WithScopeAccessRecorder(cfg.scopeAccess, cfg.now))
	}
	if cfg.stepUp != nil {
		scopeOpts = append(scopeOpts, authn.WithStepUpWindow(*cfg.stepUp, time.Now, cfg.holdsFactor))
	}
	return authn.PlatformTenant(ports.NewPlatformTenantResolver(log, identityApp))(
		authn.TenantScope(ports.NewTenantScopeResolver(identityApp).Lookup, log, scopeOpts...)(audited))
}

type serverConfig struct {
	scopeAccess authn.ScopeAccessRecorder
	writes      authn.WriteRecorder
	now         func() time.Time
	home        *homeWiring
	purchase    *purchaseapp.Application
	imports     *importsapp.Application
	people      *peopleapp.Application
	analytics   *analyticsapp.Application
	documents   *documentsapp.Application
	exports     *exportsapp.Application
	// employeeDocuments needs the documents module's files
	employeeDocuments *app.EmployeeDocuments
	bulkBudget        bulkimporthttp.Limiter
	routes            *RouteIndex
	// stepUp is the scope gate of the staff two-step sign-in (nil: off, the test trees).
	stepUp *bool
	// holdsFactor reads whether an operator holds a live factor (the session guard), with stepUp.
	holdsFactor authn.SecondFactorHeld
}

// ServerOption configures newServer; tests that build the tree without a database pass none.
type ServerOption func(*serverConfig)

// WithHome serves the Home summary (web contract A-1).
func WithHome(h homeWiring) ServerOption {
	return func(c *serverConfig) { c.home = &h }
}

// WithPurchase serves the Purchase module (suppliers, orders, goods in, bills, payments, packing
// material, job work). An option, like the Home, so the many test servers that build the tree without
// it stay as they are.
func WithPurchase(a purchaseapp.Application) ServerOption {
	return func(c *serverConfig) { c.purchase = &a }
}

// WithDocuments serves the documents module (uploaded letterhead images, ADR 0091). An option, like
// Purchase, so the test servers that build the tree without it stay as they are.
func WithDocuments(a documentsapp.Application) ServerOption {
	return func(c *serverConfig) { c.documents = &a }
}

// WithEmployeeDocuments serves the members' documents. An option, like Purchase.
func WithEmployeeDocuments(a app.EmployeeDocuments) ServerOption {
	return func(c *serverConfig) { c.employeeDocuments = &a }
}

// WithExports serves the status and file of the built exports (ADR 0094). An option, like Purchase.
func WithExports(a exportsapp.Application) ServerOption {
	return func(c *serverConfig) { c.exports = &a }
}

// WithImports serves the import log (GET /api/v1/imports, ADR 0080). An option, like Purchase, so the
// test servers that build the tree without it stay as they are.
func WithImports(a importsapp.Application) ServerOption {
	return func(c *serverConfig) { c.imports = &a }
}

// WithAnalytics serves the analytics module (activity targets). An option, like Purchase.
func WithAnalytics(a analyticsapp.Application) ServerOption {
	return func(c *serverConfig) { c.analytics = &a }
}

// WithPeople serves the people module (workday rules and holidays). An option, like Purchase.
func WithPeople(a peopleapp.Application) ServerOption {
	return func(c *serverConfig) { c.people = &a }
}

// WithBulkImports serves the bulk import routes (ADR 0080, 0081) over the per-company bulk budget their
// ports spend. An option, like Purchase, so the test servers that build the tree without it stay as
// they are.
func WithBulkImports(budget bulkimporthttp.Limiter) ServerOption {
	return func(c *serverConfig) { c.bulkBudget = budget }
}

// RouteIndex names the API route a request would be served by, from the live mux newServer builds (the
// route table main serves): [authn.RouteOf] for the audit of the writes refused before routing (review
// AUD I-2), and the gate that the spec's write routes are the live mux's (review AUD M-7). Empty until
// newServer fills it; filled before the server serves.
type RouteIndex struct{ resolve func(*http.Request) string }

// index makes x name the routes of mux (its own matching, http.ServeMux.Handler).
func (x *RouteIndex) index(mux *http.ServeMux) {
	x.resolve = func(r *http.Request) string {
		_, pattern := mux.Handler(r)
		return pattern
	}
}

// route is the pattern the live mux would serve r by ("" for none, or before newServer ran). It does not
// serve r.
func (x *RouteIndex) route(r *http.Request) string {
	if x.resolve == nil {
		return ""
	}
	return x.resolve(r)
}

// WithStepUpWindow turns on the scope gate of the staff two-step sign-in ([authn.WithStepUpWindow]):
// required is the staff mode (config Identity.StaffMfa); holds reads, from the session guard, whether an
// operator whose token lacks the factor holds one (round 2 item 3).
func WithStepUpWindow(required bool, holds authn.SecondFactorHeld) ServerOption {
	return func(c *serverConfig) { c.stepUp, c.holdsFactor = &required, holds }
}

// WithRouteIndex fills x with the mux newServer builds.
func WithRouteIndex(x *RouteIndex) ServerOption {
	return func(c *serverConfig) { c.routes = x }
}

// WithAudit installs the API's audit trail over w: the edge write audit (every write a route answers,
// one row each, ADR 0087) and the platform-access trail of an operator's reads in a foreign company
// (ADR 0076 P4). Each logs a failed row at ERROR and counts it on its own meter of meters (leadkart/api for the
// write audit, leadkart/platform for the platform-access trail); durations are on now.
func WithAudit(w StrictAuditWriter, log *slog.Logger, meters metric.MeterProvider, now func() time.Time) ServerOption {
	return func(c *serverConfig) {
		c.scopeAccess = NewScopeAccessRecorder(w, log, meters.Meter("leadkart/platform"))
		c.writes, c.now = NewWriteRecorder(w, log, meters.Meter("leadkart/api")), now
	}
}

// addRootHelpers registers humane handlers for the cross-cutting URLs
// every browser + tooling client hits unprompted (root + favicon + spec
// + docs UI). Not domain-owned — lives in the composition root per
// Mat Ryer "the host owns URL structure decisions" canon.
//
//   - GET /              → 302 redirect to /docs (Scalar UI is the
//     discoverable entrypoint for humans + AI)
//   - GET /favicon.ico   → 204 No Content (Stripe / Auth0 convention —
//     browsers stop asking after the first 204)
//   - GET /openapi.yaml  → embedded OpenAPI 3.1 spec (ADR 0046)
//   - GET /docs          → Scalar UI HTML page (renders the spec)
//   - GET /docs/         → same handler (trailing-slash tolerance)
func addRootHelpers(mux *http.ServeMux) {
	mux.Handle("GET /{$}", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/docs", http.StatusFound)
	}))
	mux.Handle("GET /favicon.ico", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.Handle("GET /openapi.yaml", openapi.SpecHandler())
	mux.Handle("GET /docs", openapi.ScalarHandler())
	mux.Handle("GET /docs/", openapi.ScalarHandler())
}
