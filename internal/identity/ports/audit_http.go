package ports

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/audit"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

// handleListMyAuditEvents serves GET /api/v1/auth/me/activity.
//
// Returns the caller's own audit-event feed — every command the
// authenticated person executed across all their memberships.
// Per ADR 0027 + 0038 — keyset pagination on (occurred_at_utc DESC,
// id DESC).
//
// Caller derivation: user_id filter comes straight from JWT.Subject
// (= person_id). No further authorization gate — caller can always
// see their own activity (privacy default per security.md "Audit
// log access").
//
// Auth: REQUIRES authenticated JWT (RequireAuth).
func handleListMyAuditEvents(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok {
			log.ErrorContext(r.Context(), "audit/me: missing claims in authenticated handler")
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}

		cursor, pageSize, ok := parsePaginationParams(w, r, pagination.BindPerson(pagination.ListIdentityMyAuditEvents, c.Subject))
		if !ok {
			return
		}

		page, err := a.Queries.ListAuditEventsByUser.Handle(r.Context(), query.ListAuditEventsByUserQuery{
			UserID:   person.ID(c.Subject),
			Cursor:   cursor,
			PageSize: pageSize,
			// the caller's membership in the company they are signed in to names them on its rows (C4-2)
			CallerTenantID:     tenant.ID(c.TenantID),
			CallerMembershipID: membership.ID(c.MembershipID),
		})
		if err != nil {
			log.ErrorContext(r.Context(), "audit/me failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, projectAuditEventsPage(page))
	})
}

// handleListTenantAuditEvents serves
// GET /api/v1/tenants/{tenantId}/audit/events.
//
// Returns the audit-event feed scoped to one tenant. Auth: the route is
// gated by authn.RequireTenantPermission (tenants.view in the PATH tenant:
// a same-tenant caller holding it or tenant.admin, a super user, or a
// slug-anchored platform operator). An X-Tenant-Id operator scope is accepted
// only when it names the same tenant as the path; a different one is a 400
// (ADR 0039). The gate re-binds the request tenant to the canonical path
// tenant; this handler only parses that path value (400 on a non-UUID).
//
// Filters, all optional (ADR 0076 A3): actor=<membership id> keeps what that member of the company
// did, active or not ("everything X did"); from (inclusive) and to (exclusive) are RFC 3339 times;
// module (repeated) and record_id (repeated, at most 20) narrow to areas and to records; sort is created:desc.
// A value that does not parse is 400 invalid_filter; an actor that is not the company's matches nothing.
func handleListTenantAuditEvents(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := parseTenantIDPath(w, r)
		if !ok {
			return
		}

		q := r.URL.Query()
		opt, err := activitySpec.ParseSortQuery(q)
		if httpanswer.ListQueryProblem(w, err) {
			return
		}
		cursor, err := pagination.DecodeFor(q.Get("cursor"), pagination.BindTenant(pagination.ListIdentityAuditEvents, tid), opt.Sort.String(), opt.Kind)
		if err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidCursor,
				"cursor failed to decode; retry without it to fetch first page")
			return
		}
		pageSize, ok := httpanswer.PageSize(w, q.Get("page_size"))
		if !ok {
			return
		}
		modules, records, err := parseActivityFilters(q)
		if httpanswer.ListQueryProblem(w, err) {
			return
		}
		var actor membership.ID
		if v := q.Get("actor"); v != "" {
			id, ok := authn.CanonicalID(v)
			if !ok {
				httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidFilter, "actor must be a membership id (UUID)")
				return
			}
			actor = membership.ID(id)
		}
		var from, to time.Time
		for name, dst := range map[string]*time.Time{"from": &from, "to": &to} {
			if v := q.Get(name); v != "" {
				at, err := time.Parse(time.RFC3339, v)
				if err != nil {
					httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidFilter, name+" must be an RFC 3339 time")
					return
				}
				*dst = at
			}
		}

		page, err := a.Queries.ListAuditEventsByTenant.Handle(r.Context(), query.ListAuditEventsByTenantQuery{
			TenantID:          tid,
			Cursor:            cursor,
			PageSize:          pageSize,
			ActorMembershipID: actor,
			From:              from,
			To:                to,
			Modules:           modules,
			RecordIDs:         records,
		})
		if err != nil {
			log.ErrorContext(r.Context(), "audit/tenant failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, projectAuditEventsPage(page))
	})
}

// parseActivityFilters reads the feed's `module` (repeated, one of [audit.Modules]) and `record_id` (repeated,
// at most [audit.MaxRecordIDs]) filters.
func parseActivityFilters(q url.Values) ([]string, []uuid.UUID, error) {
	modules, err := activitySpec.Multi(q, activityModuleFilter, func(m string) bool { return slices.Contains(audit.Modules, m) })
	if err != nil {
		return nil, nil, err
	}
	ids, err := activitySpec.Members(q, activityRecordFilter)
	if err != nil {
		return nil, nil, err
	}
	if len(ids) > audit.MaxRecordIDs {
		return nil, nil, &listquery.Error{Code: listquery.CodeTooManyValues, Detail: fmt.Sprintf("%s: at most %d records", activityRecordFilter, audit.MaxRecordIDs)}
	}
	var records []uuid.UUID
	for _, id := range ids {
		record, err := uuid.Parse(id)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", activityRecordFilter, err)
		}
		records = append(records, record)
	}
	return modules, records, nil
}

// parsePaginationParams extracts the standard ?cursor= and
// ?page_size= query parameters used by every keyset-paginated
// endpoint. Returns the decoded Cursor, the (un-clamped) page_size,
// and a "should we keep going" boolean — false means the handler
// already wrote a 400 response.
//
// Co-located here (not in pagination kit) because the package has
// no project-internal imports per its godoc; the HTTP boundary
// owns parsing.
func parsePaginationParams(w http.ResponseWriter, r *http.Request, bind pagination.Binding) (pagination.Cursor, int, bool) {
	cursor, err := pagination.Decode(r.URL.Query().Get("cursor"), bind)
	if err != nil {
		httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidCursor,
			"cursor failed to decode; retry without it to fetch first page")
		return pagination.Cursor{}, 0, false
	}
	pageSize, ok := httpanswer.PageSize(w, r.URL.Query().Get("page_size"))
	if !ok {
		return pagination.Cursor{}, 0, false
	}
	return cursor, pageSize, true
}

// projectAuditEventsPage maps the query-layer Page to the wire shape.
func projectAuditEventsPage(p pagination.Page[query.AuditEventView]) ListAuditEventsResponse {
	events := make([]AuditEventDto, 0, len(p.Items))
	for _, v := range p.Items {
		dto := AuditEventDto{
			ID:                v.ID,
			Action:            v.Action,
			ActorID:           v.ActorID,
			ActorMembershipID: v.ActorMembershipID,
			ActorName:         v.ActorName,
			ChangedBySupport:  v.BySupport,
			TenantID:          v.TenantID,
			CorrelationID:     v.CorrelationID,
			OccurredAt:        v.OccurredAt,
			DurationMs:        v.DurationMs,
			Succeeded:         v.Succeeded,
			FailureReason:     v.FailureReason,
		}
		if len(v.PayloadRaw) > 0 {
			// Payload is stored as jsonb in Postgres → returned by
			// pgx as []byte containing valid JSON. Re-emit as
			// json.RawMessage so the wire body inlines the JSON
			// structure (vs encoding the bytes as a base64 string).
			dto.Payload = json.RawMessage(v.PayloadRaw)
		}
		events = append(events, dto)
	}
	return ListAuditEventsResponse{
		Events:     events,
		HasMore:    p.HasMore,
		NextCursor: p.NextCursor,
		Sort:       query.AuditFeedSort,
	}
}

// handleListPlatformAccess serves GET /api/v1/platform/audit/access (ADR 0076 P5): the trail of
// requests LeadKart staff ran in companies that are not theirs, with the reason given at entry.
// Gated on platform.audit.view; never part of a company's own activity feed. Filters (all
// optional): operator (person id), tenant (company id), from (inclusive), to (exclusive), both RFC 3339.
func handleListPlatformAccess(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cursor, pageSize, ok := parsePaginationParams(w, r, pagination.BindPlatform(pagination.ListIdentityPlatformAccess))
		if !ok {
			return
		}
		q := r.URL.Query()
		var f audit.AccessFilter
		for name, dst := range map[string]*uuid.UUID{"operator": &f.OperatorID, "tenant": &f.TenantID} {
			if v := q.Get(name); v != "" {
				id, err := uuid.Parse(v)
				if err != nil {
					httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidFilter, name+" must be a UUID")
					return
				}
				*dst = id
			}
		}
		for name, dst := range map[string]*time.Time{"from": &f.From, "to": &f.To} {
			if v := q.Get(name); v != "" {
				at, err := time.Parse(time.RFC3339, v)
				if err != nil {
					httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidFilter, name+" must be an RFC 3339 time")
					return
				}
				*dst = at
			}
		}
		page, err := a.Queries.ListPlatformAccess.Handle(r.Context(), query.ListPlatformAccessQuery{Filter: f, Cursor: cursor, PageSize: pageSize})
		if err != nil {
			log.ErrorContext(r.Context(), "audit/platform access failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		out := ListPlatformAccessResponse{Entries: make([]PlatformAccessDto, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor}
		for _, v := range page.Items {
			out.Entries = append(out.Entries, PlatformAccessDto{
				ID: v.ID, Kind: strings.TrimPrefix(v.Action, "platform.scope."), OperatorPersonID: v.OperatorPersonID, OperatorName: v.OperatorName, TenantID: v.TenantID, TenantDisplayName: v.TenantDisplayName,
				Method: v.Method, Route: v.Route, PathIDs: v.PathIDs, Status: v.Status, Reason: v.Reason,
				OccurredAt: v.OccurredAt, DurationMs: v.DurationMs,
			})
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}
