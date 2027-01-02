package ports

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ----- GetPersonByEmail (Platform) ------------------------------------------

// handleGetPersonByEmail serves GET /api/v1/platform/persons?email=...
//
// PLATFORM-ONLY (gated by RequirePlatform at the route table). Cross-
// tenant identity probe by email — operator UX equivalent of clicking
// "Find user by email" in the platform-admin dashboard.
//
// Per ADR 0044 enumeration safety + ADR 0039 scope rules: emails are
// sensitive PII; tenant admins do NOT have an analogous endpoint
// (they search their own tenant via /v1/users?q=). The Platform gate
// already establishes authority; no inline 404 mismatch check needed.
//
// Response codes:
//   - 200 + PersonDto — found
//   - 400 invalid_email — malformed email input
//   - 404 person_not_found — no Person with that email
//   - 403 — handled by RequirePlatform middleware (caller not platform)
//   - 401 — handled by RequireFreshStamp middleware (no/stale JWT)
//
// Query-param mode (not path) because emails contain "@" and "." which
// some URL routers + access-log grep tools mangle in path positions.
// Stripe / Auth0 / GitHub all use ?email= for the same reason.
func handleGetPersonByEmail(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw := strings.TrimSpace(r.URL.Query().Get("email"))
		if raw == "" {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidEmail,
				"email query parameter is required")
			return
		}
		addr, err := email.New(raw)
		if err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidEmail, err.Error())
			return
		}

		view, err := a.Queries.GetPersonByEmail.Handle(r.Context(),
			query.GetPersonByEmailQuery{Email: addr})
		switch {
		case errors.Is(err, person.ErrNotFound):
			// Platform-tier route — operator can probe legitimately;
			// the 404 here is just "no Person with that email". No
			// enumeration concern at this layer (the gate is
			// RequirePlatform, not slug-guessability).
			httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodePersonNotFound, "")
			return
		case err != nil:
			log.ErrorContext(r.Context(), "get person by email failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		dto, err := withMfaEnrolled(r.Context(), a, projectPersonViewToDto(view))
		if err != nil {
			log.ErrorContext(r.Context(), "get person by email: mfa status failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, dto)
	})
}

// ----- ListAllTenants (Platform) --------------------------------------------

func handleListAllTenants(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		cursor, err := pagination.Decode(q.Get("cursor"), pagination.BindPlatform(pagination.ListIdentityTenants))
		if err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidCursor, "cursor failed to decode; retry without it to fetch first page")
			return
		}
		var status *tenant.Status
		if raw := strings.TrimSpace(q.Get("status")); raw != "" {
			s, perr := tenant.ParseStatus(raw)
			if perr != nil {
				httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidStatusFilter, "status must be one of active, suspended, pending")
				return
			}
			status = &s
		}
		search := strings.TrimSpace(q.Get("q"))
		switch n := utf8.RuneCountInString(search); {
		case search != "" && n < 2:
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeSearchQueryTooShort, "q must be at least 2 characters")
			return
		case n > 100:
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeSearchQueryTooLong, "q must be at most 100 characters")
			return
		}
		pageSize, ok := httpanswer.PageSize(w, q.Get("page_size"))
		if !ok {
			return
		}
		view, err := a.Queries.ListTenantsPage.Handle(r.Context(), query.ListTenantsPageQuery{
			Cursor: cursor, PageSize: pageSize, Status: status, Query: search,
		})
		if err != nil {
			log.ErrorContext(r.Context(), "list all tenants failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		out := ListAllTenantsResponse{
			Tenants: make([]TenantDto, 0, len(view.Page.Items)), HasMore: view.Page.HasMore, NextCursor: view.Page.NextCursor,
		}
		for _, v := range view.Page.Items {
			out.Tenants = append(out.Tenants, projectViewToDto(v))
		}
		if view.Counts != nil {
			out.StatusCounts = &TenantStatusCountsDto{Active: view.Counts.Active, Suspended: view.Counts.Suspended, Pending: view.Counts.Pending}
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

// ----- GetPerson ------------------------------------------------------------

func handleGetPerson(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := parsePersonIDPath(w, r)
		if !ok {
			return
		}
		dto, err := readPersonDto(r.Context(), a, id)
		switch {
		case errors.Is(err, person.ErrNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodePersonNotFound, "")
			return
		case err != nil:
			log.ErrorContext(r.Context(), "get person failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, dto)
	})
}

// ----- ListPersonMemberships -----------------------------------------------

func handleListPersonMemberships(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := parsePersonIDPath(w, r)
		if !ok {
			return
		}
		size, ok := httpanswer.PageSize(w, r.URL.Query().Get("page_size"))
		if !ok {
			return
		}
		views, err := a.Queries.ListPersonMemberships.Handle(r.Context(),
			query.ListPersonMembershipsQuery{PersonID: id})
		switch {
		case errors.Is(err, person.ErrNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodePersonNotFound, "")
			return
		case err != nil:
			log.ErrorContext(r.Context(), "list person memberships failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		page := pagination.FirstPage(views, size)
		out := ListPersonMembershipsResponse{Memberships: make([]UserDto, 0, len(page.Items)), HasMore: page.HasMore}
		for _, v := range page.Items {
			out.Memberships = append(out.Memberships, projectUserViewToDto(v))
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

// ----- GlobalSuspendPerson --------------------------------------------------

func handleGlobalSuspendPerson(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := parsePersonIDPath(w, r)
		if !ok {
			return
		}
		var req GlobalSuspendPersonRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}
		err := a.Commands.GlobalSuspendPerson.Handle(r.Context(),
			command.GlobalSuspendPersonCommand{
				PersonID: id,
				Reason:   req.Reason,
			})
		writePersonResult(w, log, r, a, id, err)
	})
}

// ----- LiftPersonGlobalSuspension -------------------------------------------

func handleLiftPersonGlobalSuspension(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := parsePersonIDPath(w, r)
		if !ok {
			return
		}
		err := a.Commands.LiftPersonGlobalSuspension.Handle(r.Context(),
			command.LiftPersonGlobalSuspensionCommand{PersonID: id})
		writePersonResult(w, log, r, a, id, err)
	})
}

// ----- UpdatePersonProfile (Platform direct) --------------------------------

func handleUpdatePersonProfile(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := parsePersonIDPath(w, r)
		if !ok {
			return
		}
		var req UpdatePersonProfileRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}
		err := a.Commands.UpdatePersonProfile.Handle(r.Context(),
			command.UpdatePersonProfileCommand{
				PersonID:  id,
				FirstName: req.FirstName,
				LastName:  req.LastName,
			})
		writePersonResult(w, log, r, a, id, err)
	})
}

// ----- helpers --------------------------------------------------------------

func parsePersonIDPath(w http.ResponseWriter, r *http.Request) (person.ID, bool) {
	id, ok := authn.CanonicalID(r.PathValue("personId"))
	if !ok {
		httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidPersonID,
			"personId path parameter must be a UUID")
		return "", false
	}
	return person.ID(id), true
}

// parseSessionIDPath extracts + canonicalises {sessionId}; writes the 400
// itself on failure.
func parseSessionIDPath(w http.ResponseWriter, r *http.Request) (string, bool) {
	id, ok := authn.CanonicalID(r.PathValue("sessionId"))
	if !ok {
		httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidSessionID,
			"sessionId path parameter must be a UUID")
		return "", false
	}
	return id, true
}

// readPersonDto is the single-person read shared by GET
// /platform/persons/{personId} and every person write's answer (ADR 0074).
func readPersonDto(ctx context.Context, a app.Application, id person.ID) (PersonDto, error) {
	view, err := a.Queries.GetPerson.Handle(ctx, query.GetPersonQuery{PersonID: id})
	if err != nil {
		return PersonDto{}, err
	}
	return withMfaEnrolled(ctx, a, projectPersonViewToDto(view))
}

// writePersonResult answers a person write (ADR 0074): the person as GET
// /platform/persons/{personId} returns it, to a caller who holds
// platform.users.view; otherwise 204 once the write has committed.
func writePersonResult(w http.ResponseWriter, log *slog.Logger, r *http.Request, a app.Application, id person.ID, err error) {
	httpanswer.Answer(w, r, httpanswer.Mutation[PersonDto]{
		Log: log, What: "read person after write", Status: http.StatusOK, Err: err,
		MapErr: func(w http.ResponseWriter, err error) { writePersonMutationError(w, log, r, err) },
		MayRead: func(ctx context.Context) bool {
			return authn.Satisfies(ctx, permission.IdentityPermissions.Platform.UsersView)
		},
		Read: func(ctx context.Context) (PersonDto, error) {
			return readPersonDto(ctx, a, id)
		},
		Hidden:    func(err error) bool { return errors.Is(err, person.ErrNotFound) },
		WriteJSON: httpanswer.WriteJSON,
	})
}

// writePersonMutationError collapses a failed Person command (err is never nil):
//
//   - person.ErrNotFound / command.ErrPersonNotFound → 404
//   - person.ErrInvalid (wrapped) → 422
//   - else → 500 + slog.ErrorContext
func writePersonMutationError(w http.ResponseWriter, log *slog.Logger, r *http.Request, err error) {
	switch {
	case writeAuthorityError(w, err):
		// ADR 0069: a person-level change that would orphan a tenant (409 last_owner_protected).
	case errors.Is(err, person.ErrNotFound),
		errors.Is(err, command.ErrPersonNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodePersonNotFound, "")
	case errors.Is(err, person.ErrInvalid):
		writeInvalid(w, ErrCodePersonInvalid, err)
	default:
		log.ErrorContext(r.Context(), "person mutation failed", "err", err)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
	}
}

func projectPersonViewToDto(v query.PersonView) PersonDto {
	return PersonDto{
		ID:                     v.ID,
		Email:                  v.Email,
		FirstName:              v.FirstName,
		LastName:               v.LastName,
		IsActive:               v.IsActive,
		IsGloballySuspended:    v.IsGloballySuspended,
		GlobalSuspensionReason: v.GlobalSuspensionReason,
		GloballySuspendedAt:    v.GloballySuspendedAt,
		CreatedAt:              v.CreatedAt,
	}
}

// ----- CreateImpersonationSession -------------------------------------------

func handleCreateImpersonationSession(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Operator identity comes from the JWT Subject claim — the
		// session is bound to the operator who created it; subsequent
		// per-request use must match. Never trust a body-supplied
		// operator id.
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok || strings.TrimSpace(c.Subject) == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		var req CreateImpersonationSessionRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}
		targetTenantID, ok := authn.CanonicalID(req.TargetTenantID)
		if !ok {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidTenantID,
				"target_tenant_id must be a UUID")
			return
		}
		// named before the command runs, so a refused start (404, 409, 422) names the company it tried; a
		// target that is not a UUID was refused above and names nothing (review AUD N-3)
		authn.NoteWriteTarget(r.Context(), authn.WriteTargetTenant, targetTenantID)
		var dur time.Duration
		if req.DurationMinutes > 0 {
			dur = time.Duration(req.DurationMinutes) * time.Minute
		}
		out, err := a.Commands.CreateImpersonationSession.Handle(r.Context(),
			command.CreateImpersonationSessionCommand{
				OperatorID:            c.Subject,
				OperatorSecurityStamp: c.SecurityStamp, // NEW (Wave 4) — pass operator's stamp into scoped token
				OperatorSessionID:     c.FamilyID,      // the operator's device session; the scoped token dies with it
				TargetTenantID:        tenancy.ID(targetTenantID),
				Reason:                req.Reason,
				Duration:              dur,
				OperatorIsSuperUser:   c.IsSuperUser,
				OperatorStepUpAt:      c.StepUpTime(),
			})
		if errors.Is(err, command.ErrImpersonationInvalid) {
			writeInvalid(w, ErrCodeImpersonationInvalid, err)
			return
		}
		if errors.Is(err, command.ErrStepUpRequired) {
			httpanswer.WriteProblem(w, http.StatusForbidden, ErrCodeStepUpRequired, "enter a code from your authenticator app first")
			return
		}
		if errors.Is(err, command.ErrImpersonationTargetMissing) {
			httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeTenantNotFound, "")
			return
		}
		if errors.Is(err, command.ErrImpersonationTargetNotActive) {
			httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeTenantNotActive, "the company is not active: its members cannot sign in and no session can be opened into it; reactivate it first")
			return
		}
		if err != nil {
			log.ErrorContext(r.Context(), "create impersonation session failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		// the write's audit row names the session it opened (ADR 0087); the company is named above
		authn.NoteWriteTarget(r.Context(), authn.WriteTargetSession, out.SessionID)
		httpanswer.WriteJSON(w, http.StatusCreated, CreateImpersonationSessionResponse{
			SessionID:               out.SessionID,
			TenantDisplayName:       out.TenantDisplayName,
			ExpiresAtUTC:            out.ExpiresAtUTC,
			AccessToken:             out.AccessToken,
			AccessTokenExpiresAtUTC: out.AccessTokenExpiresAtUTC,
			TokenType:               "Bearer",
		})
	})
}

// ----- EndImpersonationSession ----------------------------------------------

func handleEndImpersonationSession(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok || strings.TrimSpace(c.Subject) == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		sessionID, ok := parseSessionIDPath(w, r)
		if !ok {
			return
		}
		out, err := a.Commands.EndImpersonationSession.Handle(r.Context(),
			command.EndImpersonationSessionCommand{
				OperatorID:          c.Subject,
				SessionID:           sessionID,
				OperatorIsSuperUser: c.IsSuperUser,
			})
		if err != nil {
			log.ErrorContext(r.Context(), "end impersonation session failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		if out.Ended { // the write's audit row names the company the session was in (ADR 0087)
			authn.NoteWriteTarget(r.Context(), authn.WriteTargetTenant, out.TargetTenantID)
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

// ----- ListImpersonationSessions --------------------------------------------

func handleListImpersonationSessions(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok || strings.TrimSpace(c.Subject) == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		size, ok := httpanswer.PageSize(w, r.URL.Query().Get("page_size"))
		if !ok {
			return
		}
		views, err := a.Queries.ListImpersonationSessions.Handle(r.Context(),
			query.ListImpersonationSessionsQuery{OperatorID: c.Subject})
		if err != nil {
			log.ErrorContext(r.Context(), "list impersonation sessions failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		page := pagination.FirstPage(views, size)
		out := ListImpersonationSessionsResponse{
			Sessions: make([]ImpersonationSessionDto, 0, len(page.Items)),
			HasMore:  page.HasMore,
		}
		for _, v := range page.Items {
			out.Sessions = append(out.Sessions, ImpersonationSessionDto{
				SessionID:         v.SessionID,
				OperatorID:        v.OperatorID,
				TargetTenantID:    v.TargetTenantID,
				TenantDisplayName: v.TenantDisplayName,
				Reason:            v.Reason,
				CreatedAt:         v.CreatedAt,
				ExpiresAt:         v.ExpiresAt,
				ExpiresInSeconds:  max(0, int64(time.Until(v.ExpiresAt)/time.Second)),
			})
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

// ----- PlatformStats --------------------------------------------------------

// handlePlatformStats serves GET /v1/platform/stats[?delta_window=24h|7d|30d].
//
// v0.2 surface: uncached pass-through (5 base + 4 delta COUNT(*) under
// TxScopePlatform per call). Cache wiring lands in a follow-up — the
// query handler + handler signature are ALREADY shaped for it:
//
//   - Window + WindowLabel are passed through PlatformStatsQuery; a
//     cache.NewFacade[string, query.PlatformStatsView] keyed by
//     `"platform-stats:" + windowLabel` slots in here without changing
//     the handler shape.
//   - Closed-set delta_window per ADR 0040 — empty / 24h / 7d / 30d →
//     4 cache keys total. Arbitrary durations would let a misbehaving
//     client thrash the cache (rejected with ErrCodeInvalidDeltaWindow).
//   - Target TTL: 5min (HybridCache facade WithTTL option).
//
// Per ADR 0040: ?delta_window= is a closed-set query param. The
// query.ParseDeltaWindow helper enforces the set; anything outside
// returns 400 + ErrCodeInvalidDeltaWindow.
func handlePlatformStats(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		windowRaw := strings.TrimSpace(r.URL.Query().Get("delta_window"))
		dur, label, err := query.ParseDeltaWindow(windowRaw)
		if err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidDeltaWindow, err.Error())
			return
		}

		view, err := a.Queries.PlatformStats.Handle(r.Context(), query.PlatformStatsQuery{
			Window:      dur,
			WindowLabel: label,
		})
		if err != nil {
			log.ErrorContext(r.Context(), "platform stats failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}

		resp := PlatformStatsResponse{
			TenantsTotal:      view.TenantsTotal,
			TenantsActive:     view.TenantsActive,
			TenantsSuspended:  view.TenantsSuspended,
			PersonsTotal:      view.PersonsTotal,
			MembershipsActive: view.MembershipsActive,

			EmailChangeRequestsPending: view.EmailChangeRequestsPending,
		}
		if view.Deltas != nil {
			resp.Deltas = &PlatformStatsDeltas{
				Window:            view.Deltas.Window,
				TenantsTotal:      view.Deltas.TenantsTotal,
				TenantsActive:     view.Deltas.TenantsActive,
				PersonsTotal:      view.Deltas.PersonsTotal,
				MembershipsActive: view.Deltas.MembershipsActive,
			}
		}
		httpanswer.WriteJSON(w, http.StatusOK, resp)
	})
}

// _ guards the unused import stub when only some handlers are wired.
var _ = tenancy.ID("")

// withMfaEnrolled fills dto's mfa_enrolled from the person's live factor.
func withMfaEnrolled(ctx context.Context, a app.Application, dto PersonDto) (PersonDto, error) {
	v, err := a.Queries.MfaStatus.Handle(ctx, query.MfaStatusQuery{PersonID: person.ID(dto.ID)})
	if err != nil {
		return PersonDto{}, err
	}
	dto.MfaEnrolled = v.Enrolled
	return dto, nil
}
