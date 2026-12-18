package ports

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/bulkimporthttp"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/app"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

// The bulk import route this module serves (design 2026-12-12 §4.9); [AddBulkRoutes] registers it by a
// literal pattern, which the route gates scan.
const customersBulkPath = "/api/v1/crm/customers/bulk"
const leadsBulkPath = "/api/v1/crm/leads/bulk"
const followUpsBulkPath = "/api/v1/crm/follow-ups/bulk"

// What a failed retry logs.
const retryCustomersWhat = "crm: retry customers import row"

// AddBulkRoutes registers the customers import ([BulkRoutes]; workbook importer, ADR 0081) over the
// company's bulk budget, which the route spends once per dry run or commit after the chunk's start is
// checked; served once the composition root wired its command (an unwired CRM serves no such route):
//
//	POST /api/v1/crm/customers/bulk         one chunk of the Customers sheet, row by row
//	POST /api/v1/crm/customers/bulk/retry   land one held row of the customers kind again
//
// Gate: crm.customers.import (D5). LeadKart staff import through an impersonation session (preflight H1);
// under the operator's X-Tenant-Id scope the routes are read only, as every CRM write.
func AddBulkRoutes(mux *http.ServeMux, log *slog.Logger, a app.Application, budget bulkimporthttp.Limiter, verifier authn.Verifier, validator authn.StampValidator) {
	if budget == nil {
		panic("crm ports: AddBulkRoutes budget required")
	}
	imp := authn.RequirePermission(verifier, validator, permission.IdentityPermissions.Crm.Customers.Import)
	if h := a.Commands.ImportCustomers; h != nil {
		mux.Handle("POST /api/v1/crm/customers/bulk", imp(handleImportCustomers(log, h, budget)))
		mux.Handle("POST /api/v1/crm/customers/bulk/retry", imp(retryCustomers(log, h)))
	}
	leadsImp := authn.RequirePermission(verifier, validator, permission.IdentityPermissions.Crm.Leads.Import)
	if h := a.Commands.ImportLeads; h != nil {
		mux.Handle("POST /api/v1/crm/leads/bulk", leadsImp(handleImportLeads(log, h, budget)))
		mux.Handle("POST /api/v1/crm/leads/bulk/retry", leadsImp(retryLeads(log, h)))
	}
	if h := a.Commands.ImportFollowUps; h != nil {
		mux.Handle("POST /api/v1/crm/follow-ups/bulk", leadsImp(handleImportFollowUps(log, h, budget)))
		mux.Handle("POST /api/v1/crm/follow-ups/bulk/retry", leadsImp(retryFollowUps(log, h)))
	}
}

// handleImportCustomers is POST /api/v1/crm/customers/bulk: the per-row landing contract
// (bulkimporthttp.Handler). A dry run may leave import_id out (Go mints it) and answers every row's state,
// writing nothing; a commit (with X-Command-Id) lands its created and incomplete customers and holds its
// to-fix rows in the Import inbox, and answers the same 200 {import_id, results}.
func handleImportCustomers(log *slog.Logger, h *command.ImportCustomersHandler, budget bulkimporthttp.Limiter) http.Handler {
	return bulkimporthttp.Handler(log, "crm: import customers", authn.ImportCaller, budget,
		func(ctx context.Context, tid tenancy.ID, actor bulkimport.Actor, req bulkimport.LandingRequest[command.ImportCustomerRow], commandID uuid.UUID) (bulkimport.LandingResult, error) {
			return h.Handle(ctx, command.ImportCustomersCommand{TenantID: tenant.ID(tid), Actor: actor, Request: req, CommandID: commandID})
		})
}

// retryCustomers is POST …/bulk/retry (design §4.2.3): the shared bulkimporthttp.RetryHandler over the
// kind's own command, which reads the held row and lands its payload under the row's import in a
// transaction of its own, so the retry spends none of the company's budget.
func retryCustomers(log *slog.Logger, h *command.ImportCustomersHandler) http.Handler {
	return bulkimporthttp.RetryHandler(log, retryCustomersWhat, authn.ImportCaller, authn.ImportableKinds,
		func(ctx context.Context, tid tenancy.ID, actor bulkimport.Actor, retry *bulkimport.RetryOf, commandID uuid.UUID) (bulkimport.LandingResult, error) {
			return h.Handle(ctx, command.ImportCustomersCommand{TenantID: tenant.ID(tid), Actor: actor, CommandID: commandID, Retry: retry})
		})
}

// BulkRoutes are the bulk import routes this module serves: cmd/api composes every module's into the
// idempotency middleware's oversize answer.
func BulkRoutes() []bulkimporthttp.Route {
	return []bulkimporthttp.Route{{Kind: bulkimport.KindCustomers, Path: customersBulkPath}, {Kind: bulkimport.KindLeads, Path: leadsBulkPath}, {Kind: bulkimport.KindLeadFollowUps, Path: followUpsBulkPath}}
}

// handleImportLeads is POST /api/v1/crm/leads/bulk: the per-row landing contract (bulkimporthttp.Handler), as
// the customers route answers it; the leads it lands carry the stage, temperature and owner their rows name.
func handleImportLeads(log *slog.Logger, h *command.ImportLeadsHandler, budget bulkimporthttp.Limiter) http.Handler {
	return bulkimporthttp.Handler(log, "crm: import leads", authn.ImportCaller, budget,
		func(ctx context.Context, tid tenancy.ID, actor bulkimport.Actor, req bulkimport.LandingRequest[command.ImportLeadRow], commandID uuid.UUID) (bulkimport.LandingResult, error) {
			return h.Handle(ctx, command.ImportLeadsCommand{TenantID: tenant.ID(tid), Actor: actor, Request: req, CommandID: commandID})
		})
}

// retryLeads is POST /api/v1/crm/leads/bulk/retry: the shared retry of a held row of the leads kind.
func retryLeads(log *slog.Logger, h *command.ImportLeadsHandler) http.Handler {
	return bulkimporthttp.RetryHandler(log, "crm: retry leads import row", authn.ImportCaller, authn.ImportableKinds,
		func(ctx context.Context, tid tenancy.ID, actor bulkimport.Actor, retry *bulkimport.RetryOf, commandID uuid.UUID) (bulkimport.LandingResult, error) {
			return h.Handle(ctx, command.ImportLeadsCommand{TenantID: tenant.ID(tid), Actor: actor, CommandID: commandID, Retry: retry})
		})
}

// handleImportFollowUps is POST /api/v1/crm/follow-ups/bulk: the per-row landing contract for the calls of the leads
// workbook; a row whose lead has not landed yet waits for it (waiting_for the leads kind).
func handleImportFollowUps(log *slog.Logger, h *command.ImportFollowUpsHandler, budget bulkimporthttp.Limiter) http.Handler {
	return bulkimporthttp.Handler(log, "crm: import follow-ups", authn.ImportCaller, budget,
		func(ctx context.Context, tid tenancy.ID, actor bulkimport.Actor, req bulkimport.LandingRequest[command.ImportFollowUpRow], commandID uuid.UUID) (bulkimport.LandingResult, error) {
			return h.Handle(ctx, command.ImportFollowUpsCommand{TenantID: tenant.ID(tid), Actor: actor, Request: req, CommandID: commandID})
		})
}

// retryFollowUps is POST /api/v1/crm/follow-ups/bulk/retry: the shared retry of a held row of the lead_follow_ups kind.
func retryFollowUps(log *slog.Logger, h *command.ImportFollowUpsHandler) http.Handler {
	return bulkimporthttp.RetryHandler(log, "crm: retry follow-ups import row", authn.ImportCaller, authn.ImportableKinds,
		func(ctx context.Context, tid tenancy.ID, actor bulkimport.Actor, retry *bulkimport.RetryOf, commandID uuid.UUID) (bulkimport.LandingResult, error) {
			return h.Handle(ctx, command.ImportFollowUpsCommand{TenantID: tenant.ID(tid), Actor: actor, CommandID: commandID, Retry: retry})
		})
}
