package ports

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
)

// ----- GetUser --------------------------------------------------------------

func handleGetUser(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			writeError(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		id, ok := parseUserIDPath(w, r)
		if !ok {
			return
		}
		dto, ok := loadUserDto(w, log, r, a, tenant.ID(tid), id, "get user failed")
		if !ok {
			return
		}
		writeJSON(w, http.StatusOK, dto)
	})
}

// loadUserDto is the single-user read shared by GET /users/{id} and every user
// write's answer, so both carry the same body under the same scoping. On failure it
// writes the error and reports false.
func loadUserDto(w http.ResponseWriter, log *slog.Logger, r *http.Request, a app.Application, tid tenant.ID, id membership.ID, what string) (UserDto, bool) {
	view, err := a.Queries.GetUser.Handle(r.Context(), query.GetUserQuery{TenantID: tid, MembershipID: id})
	switch {
	case errors.Is(err, membership.ErrNotFound):
		writeError(w, http.StatusNotFound, ErrCodeUserNotFound, "")
		return UserDto{}, false
	case err != nil:
		log.ErrorContext(r.Context(), what, "err", err)
		writeError(w, http.StatusInternalServerError, ErrCodeInternalError, "")
		return UserDto{}, false
	}
	dto := projectUserViewToDto(view)
	// The overrides ride the single read for a caller who holds the permission
	// that changes them AND may act on this member (rank, not self). Anyone else
	// gets the user without the field: no error, nothing to learn from.
	if authn.Satisfies(r.Context(), permission.IdentityPermissions.Users.UpdatePermissions) {
		ov, oerr := a.Queries.GetUserOverrides.Handle(r.Context(), query.GetUserOverridesQuery{
			TenantID: tid, MembershipID: id, Actor: authn.AuthorityFrom(r.Context())})
		switch {
		case errors.Is(oerr, membership.ErrNotFound):
			writeError(w, http.StatusNotFound, ErrCodeUserNotFound, "")
			return UserDto{}, false
		case oerr != nil:
			log.ErrorContext(r.Context(), "get user overrides failed", "err", oerr)
			writeError(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return UserDto{}, false
		case ov.Visible:
			dto.PermissionOverrides = projectOverridesToDto(ov)
			// the version of exactly the overrides returned: the save sends it back
			dto.OverridesVersion = ov.Version
		}
	}
	return dto, true
}

// writeUserResult answers a user write: on success 200 with the user as GET
// /users/{id} returns it (the response IS the refetch, ADR 0038 web contract);
// otherwise the mapped refusal.
func writeUserResult(w http.ResponseWriter, log *slog.Logger, r *http.Request, a app.Application, id membership.ID, err error) {
	if err != nil {
		writeUserMutationError(w, log, r, err)
		return
	}
	tid, ok := tenancy.FromContext(r.Context())
	if !ok || tid == "" {
		writeError(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
		return
	}
	dto, ok := loadUserDto(w, log, r, a, tenant.ID(tid), id, "read user after write failed")
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, dto)
}

// ----- ListUsers ------------------------------------------------------------

// handleListUsers serves GET /api/v1/users with cursor pagination per
// ADR 0038. Query params:
//
//   - ?cursor=<opaque base64>  — empty / absent = first page
//   - ?page_size=<int>         — clamped to [1, 200]; default 50
//   - ?status=active|inactive|all — default active (the listing before the filter existed)
//
// Returns ACTIVE memberships unless ?status= says inactive or all; the first page
// (no cursor) also carries status_counts for the status chips.
func handleListUsers(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Tenant scope is the caller's JWT tenant_id (bridged onto ctx
		// by RequireAuth). Attempting to list a different tenant via
		// query string would have been rejected by the same JWT-bridge
		// step; we read it back here from ctx for the query payload.
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			writeError(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}

		cursor, err := pagination.Decode(r.URL.Query().Get("cursor"))
		if err != nil {
			writeError(w, http.StatusBadRequest, ErrCodeInvalidCursor,
				"cursor failed to decode; retry without it to fetch first page")
			return
		}
		pageSize, _ := strconv.Atoi(r.URL.Query().Get("page_size"))
		status, ok := membership.ParseStatusFilter(r.URL.Query().Get("status"))
		if !ok {
			writeError(w, http.StatusBadRequest, ErrCodeInvalidStatusFilter,
				"status must be one of active, inactive, all")
			return
		}

		page, err := a.Queries.ListUsersPaged.Handle(r.Context(), query.ListUsersPagedQuery{
			TenantID: tenant.ID(tid),
			Cursor:   cursor,
			PageSize: pageSize,
			Status:   status,
		})
		if err != nil {
			log.ErrorContext(r.Context(), "list users failed", "err", err)
			writeError(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}

		out := ListUsersResponse{
			Users:      make([]UserDto, 0, len(page.Items)),
			HasMore:    page.HasMore,
			NextCursor: page.NextCursor,
		}
		for _, v := range page.Items {
			out.Users = append(out.Users, projectUserViewToDto(v))
		}
		// The status chips' counts ride the FIRST page only (no cursor): they are one
		// grouped read of the tenant's rows, not something to repeat per page.
		if cursor.ID == "" && cursor.SortValue.IsZero() {
			counts, cerr := a.Queries.CountUsersByStatus.Handle(r.Context(), query.CountUsersByStatusQuery{TenantID: tenant.ID(tid)})
			if cerr != nil {
				log.ErrorContext(r.Context(), "count users by status failed", "err", cerr)
				writeError(w, http.StatusInternalServerError, ErrCodeInternalError, "")
				return
			}
			out.StatusCounts = &UserStatusCountsDto{Active: counts.Active, Inactive: counts.Inactive}
		}
		writeJSON(w, http.StatusOK, out)
	})
}

// ----- UpdateUserProfile ----------------------------------------------------

func handleUpdateUserProfile(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			writeError(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		id, ok := parseUserIDPath(w, r)
		if !ok {
			return
		}
		var req UpdateUserProfileRequest
		if !decodeFullBody(w, r, &req) {
			return
		}
		err := a.Commands.UpdateUserProfile.Handle(r.Context(), command.UpdateUserProfileCommand{
			TenantID:      tenant.ID(tid),
			MembershipID:  id,
			Designation:   req.Designation,
			Department:    req.Department,
			StatusMessage: req.StatusMessage,
			Actor:         authn.AuthorityFrom(r.Context()),
		})
		writeUserResult(w, log, r, a, id, err)
	})
}

// ----- DeactivateUser -------------------------------------------------------

func handleDeactivateUser(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			writeError(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		id, ok := parseUserIDPath(w, r)
		if !ok {
			return
		}
		var req DeactivateUserRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}
		err := a.Commands.DeactivateUser.Handle(r.Context(), command.DeactivateUserCommand{
			TenantID:     tenant.ID(tid),
			MembershipID: id,
			Reason:       req.Reason,
			Actor:        authn.AuthorityFrom(r.Context()),
		})
		writeUserResult(w, log, r, a, id, err)
	})
}

// ----- ReactivateUser -------------------------------------------------------

func handleReactivateUser(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			writeError(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		id, ok := parseUserIDPath(w, r)
		if !ok {
			return
		}
		err := a.Commands.ReactivateUser.Handle(r.Context(), command.ReactivateUserCommand{
			TenantID:     tenant.ID(tid),
			MembershipID: id,
			Actor:        authn.AuthorityFrom(r.Context()),
		})
		writeUserResult(w, log, r, a, id, err)
	})
}

// ----- AssignUserRole -------------------------------------------------------

func handleAssignUserRole(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			writeError(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		mid, ok := parseUserIDPath(w, r)
		if !ok {
			return
		}
		var req AssignUserRoleRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}
		roleID, err := role.ParseID(req.RoleID)
		if err != nil {
			writeError(w, http.StatusBadRequest, ErrCodeInvalidRoleID, "role_id must be a UUID")
			return
		}
		err = a.Commands.AssignUserRole.Handle(r.Context(), command.AssignUserRoleCommand{
			TenantID:     tenant.ID(tid),
			MembershipID: mid,
			RoleID:       roleID,
			Actor:        authn.AuthorityFrom(r.Context()),
		})
		writeUserResult(w, log, r, a, mid, err)
	})
}

// ----- RevokeUserRole -------------------------------------------------------

func handleRevokeUserRole(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			writeError(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		mid, ok := parseUserIDPath(w, r)
		if !ok {
			return
		}
		rid, ok := parseRoleIDPath(w, r)
		if !ok {
			return
		}
		err := a.Commands.RevokeUserRole.Handle(r.Context(), command.RevokeUserRoleCommand{
			TenantID:     tenant.ID(tid),
			MembershipID: mid,
			RoleID:       rid,
			Actor:        authn.AuthorityFrom(r.Context()),
		})
		writeUserResult(w, log, r, a, mid, err)
	})
}

// ----- ReplaceUserPermissionOverrides ---------------------------------------

func handleReplaceUserPermissionOverrides(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			writeError(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		mid, ok := parseUserIDPath(w, r)
		if !ok {
			return
		}
		var req ReplaceUserPermissionOverridesRequest
		if !decodeFullBody(w, r, &req) {
			return
		}
		// A blank version is a missing one: the same answer as an absent key, so a
		// client that sends "" learns the field is required instead of being told
		// the overrides changed.
		if strings.TrimSpace(req.OverridesVersion) == "" {
			const msg = "required fields are missing: overrides_version"
			writeJSON(w, http.StatusBadRequest, ErrorResponse{
				Type: problemType(ErrCodeInvalidBody), Title: http.StatusText(http.StatusBadRequest), Status: http.StatusBadRequest,
				Detail: msg, Error: ErrCodeInvalidBody, Message: msg,
				Errors: map[string][]string{"overrides_version": {"required"}},
			})
			return
		}
		err := a.Commands.ReplaceUserPermissionOverrides.Handle(r.Context(),
			command.ReplaceUserPermissionOverridesCommand{
				TenantID:         tenant.ID(tid),
				MembershipID:     mid,
				GrantedNames:     req.Granted,
				RevokedNames:     req.Revoked,
				OverridesVersion: req.OverridesVersion,
				Actor:            authn.AuthorityFrom(r.Context()),
			})
		// The live overrides are not the ones this save was made from: nothing was
		// written, the client reads the user again.
		if errors.Is(err, command.ErrOverridesChanged) {
			writeError(w, http.StatusConflict, ErrCodeOverridesChanged, "the permission overrides changed since they were read; read the user again")
			return
		}
		if errors.Is(err, command.ErrPermissionUnknown) {
			writeError(w, http.StatusUnprocessableEntity, ErrCodePermissionUnknown, err.Error())
			return
		}
		var conflict *command.OverridesConflictError
		if errors.As(err, &conflict) {
			writeValidationError(w, "a permission cannot be both granted and revoked",
				map[string][]string{"revoked": {FieldCodeAlsoGranted}})
			return
		}
		writeUserResult(w, log, r, a, mid, err)
	})
}

// ----- AssignUserManager ----------------------------------------------------

func handleAssignUserManager(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			writeError(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		mid, ok := parseUserIDPath(w, r)
		if !ok {
			return
		}
		var req AssignUserManagerRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}
		managerID, err := membership.ParseID(req.ManagerID)
		if err != nil {
			writeError(w, http.StatusBadRequest, ErrCodeInvalidManagerID, "manager_id must be a UUID")
			return
		}
		err = a.Commands.AssignUserManager.Handle(r.Context(), command.AssignUserManagerCommand{
			TenantID:     tenant.ID(tid),
			MembershipID: mid,
			ManagerID:    managerID,
			Actor:        authn.AuthorityFrom(r.Context()),
		})
		writeUserResult(w, log, r, a, mid, err)
	})
}

// ----- RemoveUserManager ----------------------------------------------------

func handleRemoveUserManager(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			writeError(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		mid, ok := parseUserIDPath(w, r)
		if !ok {
			return
		}
		err := a.Commands.RemoveUserManager.Handle(r.Context(), command.RemoveUserManagerCommand{
			TenantID:     tenant.ID(tid),
			MembershipID: mid,
			Actor:        authn.AuthorityFrom(r.Context()),
		})
		writeUserResult(w, log, r, a, mid, err)
	})
}

// ----- CreateUser -----------------------------------------------------------

func handleCreateUser(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Tenant scope is the caller's JWT tenant_id (bridged onto ctx
		// by RequireAuth). The handler trusts that scope rather than
		// taking a tenant ID in the body — matches the per-tenant
		// nature of Membership creation.
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			writeError(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		var req CreateUserRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}
		addr, err := email.New(req.Email)
		if err != nil {
			writeBadField(w, ErrCodeInvalidEmail, "email", err)
			return
		}
		// Audit chain — caller's MembershipID stamps the new user's
		// `created_by_membership_id` (migration 20260507000008).
		// Claims are guaranteed present here by the auth middleware
		// upstream of this route; defensive fallback to zero ID
		// keeps the command deterministic if a future code path
		// invokes the handler without auth.
		callerMembership := membership.ID(authn.ActorMembershipID(r.Context()))
		out, err := a.Commands.CreateUser.Handle(r.Context(), command.CreateUserCommand{
			TenantID:              tenant.ID(tid),
			Email:                 addr,
			Password:              req.Password,
			FirstName:             req.FirstName,
			LastName:              req.LastName,
			CreatedByMembershipID: callerMembership,
			Actor:                 authn.AuthorityFrom(r.Context()),
		})
		switch {
		case writeAuthorityError(w, err):
			return
		case writePasswordPolicyError(w, "password", err):
			return
		case writePasswordWorkRefusal(w, err):
			return
		case errors.Is(err, command.ErrEmailHasActiveMembership):
			writeError(w, http.StatusConflict, ErrCodeEmailHasActiveMembership,
				"this email already has an active membership in another tenant")
			return
		case errors.Is(err, membership.ErrInvalid), errors.Is(err, person.ErrInvalid):
			// person.ErrInvalid: the new member's first or last name (the route's own code)
			writeInvalid(w, ErrCodeUserInvalid, err)
			return
		case err != nil:
			log.ErrorContext(r.Context(), "create user failed", "err", err)
			writeError(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		dto, ok := loadUserDto(w, log, r, a, tenant.ID(tid), out.MembershipID, "read user after create failed")
		if !ok {
			return
		}
		writeJSON(w, http.StatusCreated, CreateUserResponse{UserDto: dto, PersonExisted: out.PersonExisted})
	})
}

// ----- helpers --------------------------------------------------------------

func parseUserIDPath(w http.ResponseWriter, r *http.Request) (membership.ID, bool) {
	id, ok := authn.CanonicalID(r.PathValue("userId"))
	if !ok {
		writeError(w, http.StatusBadRequest, ErrCodeInvalidUserID,
			"userId path parameter must be a UUID")
		return "", false
	}
	return membership.ID(id), true
}

// writeUserMutationResult collapses the small set of expected outcomes
// from a user-mutation command handler into HTTP responses.
//
//   - ADR 0069 authority refusals → [writeAuthorityError]
//   - command.ErrRoleNotFound → 404 role_not_found
//   - membership.ErrNotFound / command.ErrUserNotFound → 404
//   - membership.ErrInvalid → 422
//   - else → 500 + slog.ErrorContext
//
// err is never nil; success is [writeUserResult].
func writeUserMutationError(w http.ResponseWriter, log *slog.Logger, r *http.Request, err error) {
	switch {
	case writeAuthorityError(w, err):
		// ADR 0069 policy refusal, written by the shared translator.
	case errors.Is(err, command.ErrRoleNotFound):
		writeError(w, http.StatusNotFound, ErrCodeRoleNotFound, "")
	case errors.Is(err, membership.ErrNotFound),
		errors.Is(err, command.ErrUserNotFound):
		writeError(w, http.StatusNotFound, ErrCodeUserNotFound, "")
	case errors.Is(err, command.ErrPersonActiveElsewhere):
		writeError(w, http.StatusConflict, ErrCodePersonActiveElsewhere, "this person already has an active membership in another company")
	case errors.Is(err, membership.ErrInvalid):
		writeInvalid(w, ErrCodeUserInvalid, err)
	case errors.Is(err, person.ErrInvalid):
		// the erasure reason is blank after trimming; the message names the rule,
		// never the person's data
		writeInvalid(w, ErrCodePersonInvalid, err)
	default:
		log.ErrorContext(r.Context(), "user mutation failed", "err", err)
		writeError(w, http.StatusInternalServerError, ErrCodeInternalError, "")
	}
}

func projectUserViewToDto(v query.UserView) UserDto {
	return UserDto{
		MembershipID:  v.MembershipID,
		PersonID:      v.PersonID,
		TenantID:      v.TenantID,
		Email:         v.Email,
		FirstName:     v.FirstName,
		LastName:      v.LastName,
		Status:        v.Status,
		Designation:   v.Designation,
		Department:    v.Department,
		StatusMessage: v.StatusMessage,
		JoinedAt:      v.JoinedAt,
		LeftAt:        v.LeftAt,
		ReportsTo:     v.ReportsTo,
		RoleIDs:       v.RoleIDs,
	}
}

func projectOverridesToDto(v query.UserOverridesView) *UserPermissionOverridesDto {
	out := &UserPermissionOverridesDto{Granted: make([]GrantedOverrideDto, 0, len(v.Granted)), Revoked: v.Revoked}
	if out.Revoked == nil {
		out.Revoked = []string{}
	}
	for _, g := range v.Granted {
		out.Granted = append(out.Granted, GrantedOverrideDto{Name: g.Name, ExpiresAt: g.ExpiresAt})
	}
	return out
}

// ----- SearchMembers --------------------------------------------------------

// handleSearchMembers serves GET /api/v1/users/search?q=&limit= — the member
// picker of lead reassignment. The route's permission gate is crm.leads.assign;
// the search is scoped to the caller's effective tenant and returns display
// names and designations only.
func handleSearchMembers(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			writeError(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		hits, err := a.Queries.SearchMembers.Handle(r.Context(), query.SearchMembersQuery{
			TenantID: tenant.ID(tid), Q: r.URL.Query().Get("q"), Limit: limit})
		switch {
		case errors.Is(err, query.ErrMemberSearchQueryTooShort):
			writeError(w, http.StatusBadRequest, ErrCodeSearchQueryTooShort, "q must be at least 2 characters")
			return
		case errors.Is(err, query.ErrMemberSearchQueryTooLong):
			writeError(w, http.StatusBadRequest, ErrCodeSearchQueryTooLong, "q must be at most 100 characters")
			return
		case err != nil:
			log.ErrorContext(r.Context(), "member search failed", "err", err)
			writeError(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		out := SearchMembersResponse{Members: make([]MemberHitDto, 0, len(hits))}
		for _, h := range hits {
			out.Members = append(out.Members, MemberHitDto{MembershipID: h.MembershipID, DisplayName: h.DisplayName, Designation: h.Designation})
		}
		writeJSON(w, http.StatusOK, out)
	})
}
