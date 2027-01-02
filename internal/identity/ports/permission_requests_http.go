package ports

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permissionrequest"
)

// Wave 9.1e — Permission-elevation approval workflow HTTP handlers
// per ADR 0055.
//
// Authorization shape (ADR 0069 A6):
//   - All routes require RequireFreshStamp (auth) — population of
//     membership_id from JWT is mandatory for every operation.
//   - Submit (POST .../permission-requests): the route requires
//     identity.meta.request_permission_elevation; an impersonation session
//     cannot submit.
//   - Approve/Deny: decided by the authority policy (MayApprove / MayDeny)
//     inside the command, under the tenant lock; nothing here duplicates it.
//   - Get: the requester and anyone who may deny the request; everyone else
//     gets 404 (ADR 0044 enumeration-safety canon).
//   - Cancel: handler-inline check (caller IS the requester; mismatch
//     collapses to 404).
//   - List my requests: the caller's own. List role=approver: the pending
//     requests the policy lets the caller decide.
//
// All routes are tenant-scoped: per ADR 0062 the TenantID is extracted
// from the request's tenancy context and threaded explicitly through
// Commands + Queries to the repository layer (no ctx-tenancy GUC
// smuggling).

// ----- POST /api/v1/permission-requests ------------------------------------

func handleCreatePermissionRequest(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok || c.MembershipID == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}

		var req CreatePermissionRequestRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}

		perm, err := permission.TryFromConstant(req.Permission)
		if err != nil {
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodePermissionUnknown, err.Error())
			return
		}

		out, err := a.Commands.RequestPermissionElevation.Handle(r.Context(),
			command.RequestPermissionElevationCommand{
				TenantID:              tenancy.ID(tid),
				RequesterMembershipID: memberid.ID(c.MembershipID),
				Permission:            perm,
				DurationDays:          req.DurationDays,
				Reason:                req.Reason,
				Actor:                 query.AuthorityFrom(r.Context()),
			})
		switch {
		case writeAuthorityError(w, err):
			return
		case errors.Is(err, command.ErrUserNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeUserNotFound, "")
			return
		case errors.Is(err, command.ErrPermissionRequestRequesterInactive):
			httpanswer.WriteProblem(w, http.StatusConflict, ErrCodePermissionRequestRequesterInactive, "the requester can no longer receive the grant")
			return
		case errors.Is(err, command.ErrPermissionRequestPendingExists):
			httpanswer.WriteProblem(w, http.StatusConflict, ErrCodePermissionRequestPendingExists,
				"a pending request for this permission already exists")
			return
		case errors.Is(err, permissionrequest.ErrPermissionNotRequestable):
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodePermissionNotRequestable, err.Error())
			return
		case errors.Is(err, permissionrequest.ErrInvalidRequest),
			errors.Is(err, permissionrequest.ErrInvalidDuration):
			writeInvalid(w, ErrCodePermissionRequestInvalid, err)
			return
		case err != nil:
			log.ErrorContext(r.Context(), "create permission request failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}

		resp := CreatePermissionRequestResponse{
			RequestID: out.RequestID.String(),
			Status:    string(permissionrequest.StatePending),
		}
		if !out.ApproverMembershipID.IsZero() {
			resp.ApproverMembershipID = out.ApproverMembershipID.String()
		}
		httpanswer.WriteJSON(w, http.StatusCreated, resp)
	})
}

// ----- GET /api/v1/permission-requests (?role=requester|approver) ---------

func handleListPermissionRequests(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok || c.MembershipID == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}

		role := r.URL.Query().Get("role")
		if role == "" {
			role = "requester" // default — caller's own history.
		}
		if role != "requester" && role != "approver" {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodePermissionRequestRoleQuery,
				"role must be one of: requester, approver")
			return
		}

		var approver command.ListDecidablePermissionRequestsQuery
		var cursor pagination.Cursor
		var pageSize int
		var sort string
		if role == "approver" {
			approver, sort, ok = parseApproverQueue(w, r, tid.String())
		} else {
			sort, cursor, pageSize, ok = parseRequesterHistory(w, r, tid.String())
		}
		if !ok {
			return
		}

		var page pagination.Page[query.PermissionRequestView]
		var canApprove []bool // approver queue only, index-aligned with page.Items
		var qerr error
		switch role {
		case "approver":
			// The pending requests the policy lets the caller decide; a window
			// of the tenant's queue per call (see command.approverQueueWindow),
			// so a page may hold fewer items than page_size while has_more is true.
			var decidable command.ListDecidablePermissionRequestsResult
			approver.Actor = query.AuthorityFrom(r.Context())
			decidable, qerr = a.Commands.ListDecidablePermissionRequests.Handle(r.Context(), approver)
			reqs := pagination.Page[*permissionrequest.Request]{HasMore: decidable.Page.HasMore, NextCursor: decidable.Page.NextCursor}
			for _, d := range decidable.Page.Items {
				reqs.Items = append(reqs.Items, d.Request)
				canApprove = append(canApprove, d.CanApprove)
			}
			page = query.PermissionRequestPage(reqs)
		default: // requester
			page, qerr = a.Queries.ListMyPermissionRequests.Handle(r.Context(),
				query.ListMyPermissionRequestsQuery{
					TenantID:              tenancy.ID(tid),
					RequesterMembershipID: memberid.ID(c.MembershipID),
					Cursor:                cursor,
					PageSize:              pageSize,
				})
		}
		if writeAuthorityError(w, qerr) {
			return
		}
		if qerr != nil {
			log.ErrorContext(r.Context(), "list permission requests failed", "err", qerr, "role", role)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}

		out := ListPermissionRequestsResponse{
			Requests:   make([]PermissionRequestDto, 0, len(page.Items)),
			HasMore:    page.HasMore,
			NextCursor: page.NextCursor,
			Sort:       sort,
		}
		for i, v := range page.Items {
			dto := projectPermissionRequestViewToDto(v)
			if canApprove != nil {
				dto.CanApprove = &canApprove[i]
			}
			out.Requests = append(out.Requests, dto)
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

// ----- GET /api/v1/permission-requests/{requestId} -------------------------

func handleGetPermissionRequest(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok || c.MembershipID == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		id, ok := parsePermissionRequestIDPath(w, r)
		if !ok {
			return
		}
		dto, err := readPermissionRequestDto(r.Context(), a, tenancy.ID(tid), id)
		switch {
		case isPermissionRequestHidden(err):
			httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodePermissionRequestNotFound, "")
			return
		case err != nil:
			log.ErrorContext(r.Context(), "get permission request failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, dto)
	})
}

// readPermissionRequestDto is the single-request read shared by GET and the
// approve / deny / cancel answers (ADR 0074), so both carry the same body under
// the same visibility rule: the requester and anyone who may deny the request
// see it; everyone else, and a missing id, get the same not-found.
func readPermissionRequestDto(ctx context.Context, a app.Application, tid tenancy.ID, id permissionrequest.ID) (PermissionRequestDto, error) {
	canApprove, err := a.Commands.AuthorizePermissionRequestView.Handle(ctx, command.AuthorizePermissionRequestViewCommand{
		TenantID: tid, RequestID: id, Actor: query.AuthorityFrom(ctx),
	})
	if err != nil {
		return PermissionRequestDto{}, err
	}
	view, err := a.Queries.GetPermissionRequest.Handle(ctx,
		query.GetPermissionRequestQuery{TenantID: tid, RequestID: id})
	if err != nil {
		return PermissionRequestDto{}, err
	}
	dto := projectPermissionRequestViewToDto(view)
	dto.CanApprove = &canApprove
	return dto, nil
}

// isPermissionRequestHidden reports the read's own "not yours or not there".
func isPermissionRequestHidden(err error) bool {
	return errors.Is(err, command.ErrPermissionRequestNotFound) || errors.Is(err, permissionrequest.ErrNotFound)
}

// ----- POST /api/v1/permission-requests/{requestId}/approve ---------------

func handleApprovePermissionRequest(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok || c.MembershipID == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		id, ok := parsePermissionRequestIDPath(w, r)
		if !ok {
			return
		}
		var req ApprovePermissionRequestRequest
		// Body is OPTIONAL on Approve: empty is fine, a present one is read
		// strictly so a misspelt decision_reason is not an approval without its reason.
		if !decodeOptionalBody(w, r, &req) {
			return
		}
		err := a.Commands.ApprovePermissionRequest.Handle(r.Context(),
			command.ApprovePermissionRequestCommand{
				TenantID:       tenancy.ID(tid),
				RequestID:      id,
				DecisionReason: req.DecisionReason,
				Actor:          query.AuthorityFrom(r.Context()),
			})
		switch {
		case writeAuthorityError(w, err):
			return
		case errors.Is(err, command.ErrPermissionRequestNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodePermissionRequestNotFound, "")
			return
		case errors.Is(err, command.ErrPermissionRequestNotPending):
			httpanswer.WriteProblem(w, http.StatusConflict, ErrCodePermissionRequestNotPending, "")
			return
		case errors.Is(err, command.ErrPermissionRequestRequesterInactive):
			httpanswer.WriteProblem(w, http.StatusConflict, ErrCodePermissionRequestRequesterInactive, "the requester can no longer receive the grant")
			return
		case errors.Is(err, permissionrequest.ErrPermissionNotRequestable):
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodePermissionNotRequestable, err.Error())
			return
		case errors.Is(err, permissionrequest.ErrInvalidRequest):
			writeInvalid(w, ErrCodePermissionRequestInvalid, err)
			return
		case err != nil:
			log.ErrorContext(r.Context(), "approve permission request failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		writePermissionRequestResult(w, log, r, a, tenancy.ID(tid), id)
	})
}

// ----- POST /api/v1/permission-requests/{requestId}/deny ------------------

func handleDenyPermissionRequest(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok || c.MembershipID == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		id, ok := parsePermissionRequestIDPath(w, r)
		if !ok {
			return
		}
		var req DenyPermissionRequestRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}
		err := a.Commands.DenyPermissionRequest.Handle(r.Context(),
			command.DenyPermissionRequestCommand{
				TenantID:       tenancy.ID(tid),
				RequestID:      id,
				DecisionReason: req.DecisionReason,
				Actor:          query.AuthorityFrom(r.Context()),
			})
		switch {
		case writeAuthorityError(w, err):
			return
		case errors.Is(err, command.ErrPermissionRequestNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodePermissionRequestNotFound, "")
			return
		case errors.Is(err, command.ErrPermissionRequestNotPending):
			httpanswer.WriteProblem(w, http.StatusConflict, ErrCodePermissionRequestNotPending, "")
			return
		case errors.Is(err, permissionrequest.ErrInvalidRequest):
			writeInvalid(w, ErrCodePermissionRequestInvalid, err)
			return
		case err != nil:
			log.ErrorContext(r.Context(), "deny permission request failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		writePermissionRequestResult(w, log, r, a, tenancy.ID(tid), id)
	})
}

// ----- POST /api/v1/permission-requests/{requestId}/cancel ----------------

func handleCancelPermissionRequest(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := authn.ClaimsFromContext(r.Context())
		if !ok || c.MembershipID == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		id, ok := parsePermissionRequestIDPath(w, r)
		if !ok {
			return
		}
		err := a.Commands.CancelPermissionRequest.Handle(r.Context(),
			command.CancelPermissionRequestCommand{
				TenantID:              tenancy.ID(tid),
				RequestID:             id,
				RequesterMembershipID: memberid.ID(c.MembershipID),
			})
		switch {
		case errors.Is(err, command.ErrPermissionRequestNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodePermissionRequestNotFound, "")
			return
		case errors.Is(err, command.ErrPermissionRequestNotPending):
			httpanswer.WriteProblem(w, http.StatusConflict, ErrCodePermissionRequestNotPending, "")
			return
		case err != nil:
			log.ErrorContext(r.Context(), "cancel permission request failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		writePermissionRequestResult(w, log, r, a, tenancy.ID(tid), id)
	})
}

// writePermissionRequestResult answers a successful decision or cancel (ADR
// 0074): the request as GET /permission-requests/{requestId} returns it, under
// the same visibility rule; a decider the rule hides it from gets 204.
func writePermissionRequestResult(w http.ResponseWriter, log *slog.Logger, r *http.Request, a app.Application, tid tenancy.ID, id permissionrequest.ID) {
	httpanswer.Answer(w, r, httpanswer.Mutation[PermissionRequestDto]{
		Log: log, What: "read permission request after write", Status: http.StatusOK,
		Read: func(ctx context.Context) (PermissionRequestDto, error) {
			return readPermissionRequestDto(ctx, a, tid, id)
		},
		Hidden:    isPermissionRequestHidden,
		WriteJSON: httpanswer.WriteJSON,
	})
}

// ----- helpers --------------------------------------------------------------

// parsePermissionRequestIDPath extracts + validates {requestId} from
// the URL. Writes the 400 response itself on failure and returns
// (zero, false).
func parsePermissionRequestIDPath(w http.ResponseWriter, r *http.Request) (permissionrequest.ID, bool) {
	id, ok := authn.CanonicalID(r.PathValue("requestId"))
	if !ok {
		httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidPermissionRequestID,
			"requestId path parameter must be a UUID")
		return "", false
	}
	return permissionrequest.ID(id), true
}

// projectPermissionRequestViewToDto maps the query-view onto the wire
// DTO. Pure shape translation — no logic.
func projectPermissionRequestViewToDto(v query.PermissionRequestView) PermissionRequestDto {
	return PermissionRequestDto{
		ID:                    v.ID,
		TenantID:              v.TenantID,
		RequesterMembershipID: v.RequesterMembershipID,
		Permission:            v.Permission,
		DurationDays:          v.DurationDays,
		Reason:                v.Reason,
		State:                 v.State,
		ApproverMembershipID:  v.ApproverMembershipID,
		DecidedAt:             v.DecidedAt,
		DecisionReason:        v.DecisionReason,
		CancelCause:           v.CancelCause,
		ExpiresAt:             v.ExpiresAt,
		CreatedAt:             v.CreatedAt,
		UpdatedAt:             v.UpdatedAt,
	}
}
