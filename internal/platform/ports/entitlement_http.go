package ports

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/platform/app"
	"github.com/leadkart/leadkart-go/internal/platform/app/command"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/leadaccount"
)

// ErrCodeTenantNotFound is the refusal for a company that has no lead account (or does not exist).
const ErrCodeTenantNotFound = "tenant_not_found"

// AddEntitlementRoutes registers the staff's entitlement routes (platform plane; impersonation refused):
//
//	GET /api/v1/platform/lead-entitlements              page of companies (platform.lead_entitlements.manage)
//	GET /api/v1/platform/lead-entitlements/{tenantId}   one company's
//	PUT /api/v1/platform/lead-entitlements/{tenantId}   set it; inside that company's scope (tenant_scope_reason_required otherwise)
func AddEntitlementRoutes(mux *http.ServeMux, log *slog.Logger, a app.Application, verifier authn.Verifier, stampValidator authn.StampValidator) {
	if verifier == nil || stampValidator == nil {
		return
	}
	gate := authn.RequirePlatformGate(verifier, stampValidator)(permission.IdentityPermissions.PlatformLeadEntitlements.Manage)
	inScope := authn.TenantScopeMatchesPath("tenantId")
	mux.Handle("GET /api/v1/platform/lead-entitlements", gate(handleListEntitlements(log, a)))
	mux.Handle("GET /api/v1/platform/lead-entitlements/{tenantId}", inScope(gate(handleGetEntitlement(log, a))))
	mux.Handle("PUT /api/v1/platform/lead-entitlements/{tenantId}", inScope(gate(handleSetEntitlement(log, a))))
}

func handleListEntitlements(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		sort, err := entitlementsSpec.ParseSortQuery(q)
		if err != nil {
			listFault(w, r, log, err)
			return
		}
		modes, err := entitlementsSpec.Multi(q, "mode", func(m string) bool {
			return m == string(leadaccount.ModePaid) || m == string(leadaccount.ModeComplimentary)
		})
		if err != nil {
			listFault(w, r, log, err)
			return
		}
		ended, err := entitlementsSpec.Flag(q, "ended")
		if err != nil {
			listFault(w, r, log, err)
			return
		}
		prefix, err := entitlementsSpec.PrefixQuery(q, "q", 2, 100)
		if err != nil {
			listFault(w, r, log, err)
			return
		}
		cursor, ok := decodeListCursor(w, r, log, q, pagination.BindPlatform(pagination.ListPlatformEntitlements), sort)
		if !ok {
			return
		}
		pageSize, ok := parsePageSize(w, r)
		if !ok {
			return
		}
		f := query.EntitlementFilter{Modes: modes, Ended: ended}
		if key := strings.ToLower(strings.TrimSpace(prefix)); key != "" {
			f.PrefixFrom, f.PrefixTo = key, key+"\U0010FFFF"
		}
		page, err := a.Queries.ListEntitlements.Handle(r.Context(), query.ListEntitlementsQuery{Sort: sort.Sort, Filter: f, Cursor: cursor, PageSize: pageSize})
		if err != nil {
			log.ErrorContext(r.Context(), "list entitlements failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		out := ListEntitlementsResponse{Items: make([]EntitlementDto, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor, Sort: sort.Sort.String()}
		for _, v := range page.Items {
			out.Items = append(out.Items, entitlementDto(v))
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

// decodeListCursor decodes the list's ?cursor= under its binding and its sort; a cursor that does not open is answered here (ok false).
func decodeListCursor(w http.ResponseWriter, r *http.Request, log *slog.Logger, q url.Values, bind pagination.Binding, sort listquery.SortOption) (pagination.Cursor, bool) {
	cursor, err := pagination.DecodeFor(q.Get("cursor"), bind, sort.Sort.String(), sort.Kind)
	if err != nil {
		listFault(w, r, log, err)
		return pagination.Cursor{}, false
	}
	return cursor, true
}

// listFault answers a refused list query, or logs and answers 500 for a fault of the handler's own.
func listFault(w http.ResponseWriter, r *http.Request, log *slog.Logger, err error) {
	if httpanswer.ListQueryProblem(w, err) {
		return
	}
	log.ErrorContext(r.Context(), "list query failed", "err", err)
	httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
}

func handleGetEntitlement(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tenantID, ok := authn.CanonicalID(r.PathValue("tenantId"))
		if !ok {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidTenantID, "tenantId must be a UUID")
			return
		}
		v, err := readEntitlementDto(r.Context(), a, leadaccount.TenantID(tenantID))
		switch {
		case errors.Is(err, leadaccount.ErrNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeTenantNotFound, "")
		case err != nil:
			log.ErrorContext(r.Context(), "get entitlement failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
		default:
			httpanswer.WriteJSON(w, http.StatusOK, v)
		}
	})
}

// readEntitlementDto is the one loader of the entitlement resource: the GET answers it, so does the PUT.
func readEntitlementDto(ctx context.Context, a app.Application, tenantID leadaccount.TenantID) (EntitlementDto, error) {
	v, err := a.Queries.GetEntitlement.Handle(ctx, query.GetEntitlementQuery{TenantID: tenantID})
	if err != nil {
		return EntitlementDto{}, err
	}
	return entitlementDto(v), nil
}

func handleSetEntitlement(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tenantID, ok := authn.CanonicalID(r.PathValue("tenantId"))
		if !ok {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidTenantID, "tenantId must be a UUID")
			return
		}
		var req SetEntitlementRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}
		var endsOn *time.Time
		if req.EndsOn != nil {
			d, err := time.Parse(time.DateOnly, *req.EndsOn)
			if err != nil {
				httpanswer.WriteFieldProblem(w, http.StatusUnprocessableEntity, httpanswer.ErrCodeValidationFailed, "ends_on must be YYYY-MM-DD", map[string][]string{"ends_on": {"invalid"}})
				return
			}
			endsOn = &d
		}
		claims, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeMembershipContextRequired, "")
			return
		}
		err := a.Commands.SetEntitlement.Handle(r.Context(), command.SetEntitlementCommand{
			TenantID: leadaccount.TenantID(tenantID), Mode: leadaccount.PricingMode(req.Mode), AllowanceTotal: req.AllowanceTotal,
			EndsOn: endsOn, DailyCap: req.DailyCap, ByPerson: claims.Subject, Reason: req.Reason,
		})
		httpanswer.Answer(w, r, httpanswer.Mutation[EntitlementDto]{
			Log: log, What: "read entitlement after write", Status: http.StatusOK, Err: err, WriteJSON: httpanswer.WriteJSON,
			// the PUT's gate is the GET's: the route admits only holders of the manage permission
			Read: func(ctx context.Context) (EntitlementDto, error) {
				return readEntitlementDto(ctx, a, leadaccount.TenantID(tenantID))
			},
			MapErr: func(w http.ResponseWriter, err error) { mapSetEntitlementError(w, log, r, err) },
		})
	})
}

func mapSetEntitlementError(w http.ResponseWriter, log *slog.Logger, r *http.Request, err error) {
	switch {
	case errors.Is(err, leadaccount.ErrNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeTenantNotFound, "")
	case httpanswer.WriteInputRefusal(w, err):
	case errors.Is(err, leadaccount.ErrInvalid):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, "invalid_entitlement", err.Error())
	default:
		log.ErrorContext(r.Context(), "set entitlement failed", "err", err)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
	}
}

func entitlementDto(v query.EntitlementView) EntitlementDto {
	d := EntitlementDto{
		TenantID: v.TenantID, CompanyName: v.CompanyName, Slug: v.Slug, Mode: v.Mode, AllowanceTotal: v.AllowanceTotal,
		AllowanceUsed: v.AllowanceUsed, AllowanceLeft: v.AllowanceLeft(), DailyCap: v.DailyCap, UsedToday: v.UsedToday,
	}
	if v.EndsOn != nil {
		s := v.EndsOn.Format(time.DateOnly)
		d.EndsOn = &s
	}
	if v.SetAt != nil {
		s := v.SetAt.UTC().Format(time.RFC3339Nano)
		d.SetAt = &s
	}
	if v.SetByPersonID != "" {
		d.SetByPersonID = &v.SetByPersonID
	}
	return d
}
