package ports

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

// ----- GetUser --------------------------------------------------------------

func handleGetUser(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		id, ok := parseUserIDPath(w, r)
		if !ok {
			return
		}
		dto, err := readUserDto(r.Context(), a, tenancy.ID(tid), id)
		if err != nil {
			writeUserReadError(w, log, r, err)
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, dto)
	})
}

// readUserDto is the single-user read shared by GET /users/{id} and every user
// write's answer (ADR 0074), so both carry the same body under the same
// scoping and field gates.
func readUserDto(ctx context.Context, a app.Application, tid tenancy.ID, id memberid.ID) (UserDto, error) {
	view, err := a.Queries.GetUser.Handle(ctx, query.GetUserQuery{TenantID: tid, MembershipID: id})
	if err != nil {
		return UserDto{}, err
	}
	dto := projectUserViewToDto(view)
	dto.Mobile = mobileFor(ctx, view)
	if dto.Status == membership.StatusLeft.String() {
		// one index probe, for a member who left only. Kept in the request goroutine on purpose
		// (LVR-M16): read side by side in goroutines, a panic in either would escape the HTTP recoverer.
		hv, herr := a.Queries.GetHandover.Handle(ctx, query.GetHandoverQuery{TenantID: tid, MembershipID: id})
		if herr != nil {
			return UserDto{}, herr
		}
		dto.Handover = projectHandoverToDto(hv)
	}
	// The overrides ride the single read for a caller who holds the permission
	// that changes them AND may act on this member (rank, not self). Anyone else
	// gets the user without the field: no error, nothing to learn from.
	if authn.Satisfies(ctx, permission.IdentityPermissions.Users.UpdatePermissions) {
		ov, oerr := a.Queries.GetUserOverrides.Handle(ctx, query.GetUserOverridesQuery{
			TenantID: tid, MembershipID: id, Actor: query.AuthorityFrom(ctx)})
		if oerr != nil {
			return UserDto{}, oerr
		}
		if ov.Visible {
			dto.PermissionOverrides = projectOverridesToDto(ov)
			// the version of exactly the overrides returned: the save sends it back
			dto.OverridesVersion = ov.Version
		}
	}
	return dto, nil
}

// writeUserReadError answers a failed GET /users/{id}.
func writeUserReadError(w http.ResponseWriter, log *slog.Logger, r *http.Request, err error) {
	if errors.Is(err, membership.ErrNotFound) {
		httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeUserNotFound, "")
		return
	}
	log.ErrorContext(r.Context(), "get user failed", "err", err)
	httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
}

// answerUser is the shared answer for a user write (ADR 0074): the user as GET
// /users/{id} returns it to this caller, under that route's own self-or-view
// gate. mk wraps the read for a create's extra fields; status is 200 or 201.
func answerUser[T any](w http.ResponseWriter, log *slog.Logger, r *http.Request, a app.Application, tid tenancy.ID, id memberid.ID, status int, err error, mk func(UserDto) T) { // arch-test:bare-any-generic — response wrapper; T is only marshalled.
	httpanswer.Answer(w, r, httpanswer.Mutation[T]{
		Log: log, What: "read user after write", Status: status, CreatedID: string(id), Err: err,
		MapErr: func(w http.ResponseWriter, err error) { writeUserMutationError(w, log, r, err) },
		MayRead: func(ctx context.Context) bool {
			return authn.MaySelfOrSatisfy(ctx, string(id), permission.IdentityPermissions.Users.View)
		},
		Read: func(ctx context.Context) (T, error) {
			dto, rerr := readUserDto(ctx, a, tid, id)
			if rerr != nil {
				var zero T
				return zero, rerr
			}
			return mk(dto), nil
		},
		WriteJSON: httpanswer.WriteJSON,
	})
}

// writeUserResult answers an update of an existing user: 200 with the GET's body.
func writeUserResult(w http.ResponseWriter, log *slog.Logger, r *http.Request, a app.Application, tid tenancy.ID, id memberid.ID, err error) {
	answerUser(w, log, r, a, tid, id, http.StatusOK, err, func(d UserDto) UserDto { return d })
}

// ----- ListUsers ------------------------------------------------------------

// handleListUsers serves GET /api/v1/users with cursor pagination per
// ADR 0038. Query params:
//
//   - ?cursor=<opaque base64>  — empty / absent = first page
//   - ?page_size=<int>         — clamped to [1, 200]; default 50
//   - ?status=active|inactive|left|all — default active (the listing before the filter existed)
//
// Returns ACTIVE memberships unless ?status= says inactive, left or all; the first page
// (no cursor) also carries status_counts for the status chips.
func handleListUsers(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Tenant scope is the caller's JWT tenant_id (bridged onto ctx
		// by RequireAuth). Attempting to list a different tenant via
		// query string would have been rejected by the same JWT-bridge
		// step; we read it back here from ctx for the query payload.
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}

		opt, err := usersSpec.ParseSortQuery(r.URL.Query())
		if httpanswer.ListQueryProblem(w, err) {
			return
		}
		cursor, err := pagination.DecodeFor(r.URL.Query().Get("cursor"), pagination.BindTenant(pagination.ListIdentityUsers, tid), opt.Sort.String(), opt.Kind)
		if httpanswer.ListQueryProblem(w, err) {
			return
		}
		cursor.Key = opt.Sort.String()
		pageSize, ok := httpanswer.PageSize(w, r.URL.Query().Get("page_size"))
		if !ok {
			return
		}
		status, ok := membership.ParseStatusFilter(r.URL.Query().Get("status"))
		if !ok {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidStatusFilter,
				"status must be one of active, inactive, left, all")
			return
		}

		filters, ok := parseUserListFilters(w, r)
		if !ok {
			return
		}
		// "Direct reports, any status" (ADR 0076 5.1): a leaver's reports are listed whatever their
		// status unless the caller names one.
		if !filters.ReportsTo.IsZero() && r.URL.Query().Get("status") == "" {
			status = membership.FilterAll
		}

		page, err := a.Queries.ListUsersPaged.Handle(r.Context(), query.ListUsersPagedQuery{
			TenantID:  tenancy.ID(tid),
			Cursor:    cursor,
			PageSize:  pageSize,
			Status:    status,
			ReportsTo: filters.ReportsTo,
			Manager:   filters.Manager,
			RoleID:    filters.RoleID,
			Query:     filters.Query,
			ImportID:  filters.ImportID,

			Department:     filters.Department,
			EmploymentType: filters.EmploymentType,
			Sort:           membership.SortField(opt.Sort.Key),
			Ascending:      opt.Sort.Dir == listquery.Asc,
		})
		if err != nil {
			log.ErrorContext(r.Context(), "list users failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}

		out := ListUsersResponse{
			Users:      make([]UserDto, 0, len(page.Items)),
			HasMore:    page.HasMore,
			NextCursor: page.NextCursor,
		}
		for _, v := range page.Items {
			dto := projectUserViewToDto(v)
			dto.Mobile = mobileFor(r.Context(), v)
			out.Users = append(out.Users, dto)
		}
		if err := attachHandovers(r.Context(), a, tenancy.ID(tid), out.Users); err != nil {
			log.ErrorContext(r.Context(), "list users: handovers failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		// The status chips' counts ride the FIRST page only (no cursor): they are one
		// grouped read of the tenant's rows, not something to repeat per page.
		if cursor.ID == "" && cursor.SortValue.IsZero() {
			counts, cerr := a.Queries.CountUsersByStatus.Handle(r.Context(), query.CountUsersByStatusQuery{TenantID: tenancy.ID(tid)})
			if cerr != nil {
				log.ErrorContext(r.Context(), "count users by status failed", "err", cerr)
				httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
				return
			}
			out.StatusCounts = &UserStatusCountsDto{Active: counts.Active, Inactive: counts.Inactive, Left: counts.Left}
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

// userListFilters are the narrowings of GET /users beyond the status.
type userListFilters struct {
	ReportsTo memberid.ID
	Manager   membership.ManagerFilter
	RoleID    role.ID
	Query     string
	// ImportID keeps the members one bulk import created (canonical UUID), "" for no filter.
	ImportID       string
	Department     string
	EmploymentType membership.EmploymentType
}

// parseUserListFilters reads ?reports_to= (a member id), ?manager=none|left and ?role= (a role
// id) and ?import_id= (a bulk import's id); a value that does not parse is 400 invalid_filter
// naming the parameter.
func parseUserListFilters(w http.ResponseWriter, r *http.Request) (userListFilters, bool) {
	q := r.URL.Query()
	var f userListFilters
	if v := q.Get("reports_to"); v != "" {
		id, ok := authn.CanonicalID(v)
		if !ok {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidFilter, "reports_to must be a UUID")
			return f, false
		}
		f.ReportsTo = memberid.ID(id)
	}
	if v := q.Get("role"); v != "" {
		id, err := role.ParseID(v)
		if err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidFilter, "role must be a UUID")
			return f, false
		}
		f.RoleID = id
	}
	if v := q.Get("import_id"); v != "" {
		id, ok := authn.CanonicalID(v)
		if !ok {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidFilter, "import_id must be a UUID")
			return f, false
		}
		f.ImportID = id
	}
	m, ok := membership.ParseManagerFilter(q.Get("manager"))
	if !ok {
		httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidFilter, "manager must be one of none, left")
		return f, false
	}
	f.Manager = m
	f.Department = strings.TrimSpace(q.Get("department"))
	if v := q.Get("employment_type"); v != "" {
		t, err := membership.ParseEmploymentType(v)
		if err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidFilter,
				"employment_type must be one of full_time, part_time, contract, intern")
			return f, false
		}
		f.EmploymentType = t
	}
	if raw := strings.TrimSpace(q.Get("q")); raw != "" {
		switch n := utf8.RuneCountInString(raw); {
		case n < 2:
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeSearchQueryTooShort, "q must be at least 2 characters")
			return f, false
		case n > 100:
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeSearchQueryTooLong, "q must be at most 100 characters")
			return f, false
		}
		f.Query = raw
	}
	return f, true
}

// ----- UpdateUserProfile ----------------------------------------------------

func handleUpdateUserProfile(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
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
			TenantID:      tenancy.ID(tid),
			MembershipID:  id,
			Designation:   req.Designation,
			Department:    req.Department,
			StatusMessage: req.StatusMessage,
			Mobile:        req.Mobile,
			Actor:         query.AuthorityFrom(r.Context()),
		})
		writeUserResult(w, log, r, a, tenancy.ID(tid), id, err)
	})
}

// ----- SetEmployment --------------------------------------------------------

// handleSetEmployment serves PUT /api/v1/users/{userId}/employment-details: 200 with the member.
func handleSetEmployment(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		id, ok := parseUserIDPath(w, r)
		if !ok {
			return
		}
		var req SetEmploymentRequest
		if !decodeFullBody(w, r, &req) {
			return
		}
		var joinedOn time.Time
		if req.JoinedOn != "" {
			d, err := time.Parse(time.DateOnly, req.JoinedOn)
			if err != nil {
				httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "joined_on must be a date (YYYY-MM-DD)")
				return
			}
			joinedOn = d
		}
		err := a.Commands.SetEmployment.Handle(r.Context(), command.SetEmploymentCommand{
			TenantID:       tenancy.ID(tid),
			MembershipID:   id,
			JoinedOn:       joinedOn,
			EmploymentType: membership.EmploymentType(req.EmploymentType),
			Actor:          query.AuthorityFrom(r.Context()),
		})
		writeUserResult(w, log, r, a, tenancy.ID(tid), id, err)
	})
}

// ----- SwitchOffUser --------------------------------------------------------

// handleSwitchOffUser serves POST /api/v1/users/{userId}/switch-offs (ADR 0079): 200 with the
// member as GET /users/{userId} answers it; a member who has left is 409 user_left.
func handleSwitchOffUser(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		id, ok := parseUserIDPath(w, r)
		if !ok {
			return
		}
		var req SwitchOffUserRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}
		err := a.Commands.SwitchOffUser.Handle(r.Context(), command.SwitchOffUserCommand{
			TenantID:     tenancy.ID(tid),
			MembershipID: id,
			Reason:       req.Reason,
			Actor:        query.AuthorityFrom(r.Context()),
		})
		writeUserResult(w, log, r, a, tenancy.ID(tid), id, err)
	})
}

// ----- MarkUserLeft ---------------------------------------------------------

// handleMarkUserLeft serves POST /api/v1/users/{userId}/departures (ADR 0077, 0079).
func handleMarkUserLeft(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		id, ok := parseUserIDPath(w, r)
		if !ok {
			return
		}
		var req MarkUserLeftRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}
		ho, ok := parseHandoverRequest(w, req.Handover)
		if !ok {
			return
		}
		leads, tasks := handoverReaches(r.Context())
		err := a.Commands.MarkMemberLeft.Handle(r.Context(), command.MarkMemberLeftCommand{
			TenantID:     tenancy.ID(tid),
			MembershipID: id,
			Reason:       req.Reason,
			Actor:        query.AuthorityFrom(r.Context()),
			Handover:     ho,
			LeadReach:    leads,
			TaskReach:    tasks,
		})
		writeUserResult(w, log, r, a, tenancy.ID(tid), id, err)
	})
}

// ----- ReactivateUser -------------------------------------------------------

func handleReactivateUser(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		id, ok := parseUserIDPath(w, r)
		if !ok {
			return
		}
		// Re-review 2 RR2-C1: the reactivation issues a fresh temporary password, answered
		// once like a reset (201, no-store), whoever the person is (ADR 0079 amendment: a
		// login is (company, email)).
		res, err := a.Commands.ReactivateUser.Handle(r.Context(), command.ReactivateUserCommand{
			TenantID:     tenancy.ID(tid),
			MembershipID: id,
			Actor:        query.AuthorityFrom(r.Context()),
		})
		if err != nil {
			writeCredentialError(w, log, r, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		httpanswer.WriteJSON(w, http.StatusCreated, ReactivateUserResponse{TemporaryPassword: res.TemporaryPassword})
	})
}

// ----- ActivateUsers --------------------------------------------------------

// handleActivateUsers serves POST /api/v1/users/activations (ADR 0079): 200 with every member
// activated (named, each temporary password shown once: no-store, never replayed), the named
// members skipped, and what remains. A body that names neither, both, more than
// [command.ActivationBatchMax] ids, one twice or one that is not a UUID is 400 invalid_body.
func handleActivateUsers(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		var req ActivateUsersRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}
		ids := make([]memberid.ID, 0, len(req.MembershipIDs))
		for _, raw := range req.MembershipIDs {
			id, ok := authn.CanonicalID(raw)
			if !ok {
				httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "membership_ids must be UUIDs")
				return
			}
			ids = append(ids, memberid.ID(id))
		}
		res, err := a.Commands.ActivateUsers.Handle(r.Context(), command.ActivateUsersCommand{
			TenantID:      tenancy.ID(tid),
			MembershipIDs: ids,
			AllInactive:   req.AllInactive,
			Reason:        req.Reason,
			Actor:         query.AuthorityFrom(r.Context()),
		})
		if err != nil {
			writeActivationError(w, log, r, err)
			return
		}
		out := ActivateUsersResponse{Activated: make([]ActivatedUserDto, 0, len(res.Activated)), Skipped: make([]SkippedUserDto, 0, len(res.Skipped)),
			Remaining: res.Remaining, NotAllowed: res.NotAllowed}
		for _, u := range res.Activated {
			out.Activated = append(out.Activated, ActivatedUserDto{MembershipID: u.MembershipID.String(), Name: u.DisplayName, Email: u.Email,
				TemporaryPassword: u.TemporaryPassword})
		}
		for _, s := range res.Skipped {
			out.Skipped = append(out.Skipped, SkippedUserDto{MembershipID: s.MembershipID.String(), Code: s.Code, Name: s.DisplayName, Email: s.Email})
		}
		w.Header().Set("Cache-Control", "no-store")
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

// writeActivationError maps a refused activation: the request's shape (400), the reason's text
// rule (422), else the credential surface's answers (the budget's 429, the Argon2 gate's 503, the
// authority refusals).
func writeActivationError(w http.ResponseWriter, log *slog.Logger, r *http.Request, err error) {
	switch {
	case errors.Is(err, command.ErrActivationRequestInvalid):
		httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody,
			"name 1 to 50 distinct membership_ids or set all_inactive, not both")
	case errors.Is(err, textlimit.ErrInvalid), errors.Is(err, membership.ErrInvalid):
		writeUserMutationError(w, log, r, err)
	default:
		writeCredentialError(w, log, r, err)
	}
}

// ----- AssignUserRole -------------------------------------------------------

func handleAssignUserRole(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		mid, ok := parseUserIDPath(w, r)
		if !ok {
			return
		}
		var req AssignUserRoleRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}
		roleID, err := role.ParseID(req.RoleID)
		if err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidRoleID, "role_id must be a UUID")
			return
		}
		err = a.Commands.AssignUserRole.Handle(r.Context(), command.AssignUserRoleCommand{
			TenantID:     tenancy.ID(tid),
			MembershipID: mid,
			RoleID:       roleID,
			Actor:        query.AuthorityFrom(r.Context()),
		})
		writeUserResult(w, log, r, a, tenancy.ID(tid), mid, err)
	})
}

// ----- RevokeUserRole -------------------------------------------------------

func handleRevokeUserRole(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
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
			TenantID:     tenancy.ID(tid),
			MembershipID: mid,
			RoleID:       rid,
			Actor:        query.AuthorityFrom(r.Context()),
		})
		writeUserResult(w, log, r, a, tenancy.ID(tid), mid, err)
	})
}

// ----- ReplaceUserPermissionOverrides ---------------------------------------

func handleReplaceUserPermissionOverrides(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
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
			httpanswer.WriteJSON(w, http.StatusBadRequest, ErrorResponse{
				Type: httpanswer.ProblemType(ErrCodeInvalidBody), Title: http.StatusText(http.StatusBadRequest), Status: http.StatusBadRequest,
				Detail: msg, Error: ErrCodeInvalidBody, Message: msg,
				Errors: map[string][]string{"overrides_version": {"required"}},
			})
			return
		}
		err := a.Commands.ReplaceUserPermissionOverrides.Handle(r.Context(),
			command.ReplaceUserPermissionOverridesCommand{
				TenantID:         tenancy.ID(tid),
				MembershipID:     mid,
				GrantedNames:     req.Granted,
				RevokedNames:     req.Revoked,
				OverridesVersion: req.OverridesVersion,
				Actor:            query.AuthorityFrom(r.Context()),
			})
		// The live overrides are not the ones this save was made from: nothing was
		// written, the client reads the user again.
		if errors.Is(err, command.ErrOverridesChanged) {
			httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeOverridesChanged, "the permission overrides changed since they were read; read the user again")
			return
		}
		if errors.Is(err, command.ErrPermissionUnknown) {
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodePermissionUnknown, err.Error())
			return
		}
		var conflict *command.OverridesConflictError
		if errors.As(err, &conflict) {
			writeValidationError(w, "a permission cannot be both granted and revoked",
				map[string][]string{"revoked": {FieldCodeAlsoGranted}})
			return
		}
		writeUserResult(w, log, r, a, tenancy.ID(tid), mid, err)
	})
}

// ----- AssignUserManager ----------------------------------------------------

func handleAssignUserManager(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		mid, ok := parseUserIDPath(w, r)
		if !ok {
			return
		}
		var req AssignUserManagerRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}
		managerID, err := membership.ParseID(req.ManagerID)
		if err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidManagerID, "manager_id must be a UUID")
			return
		}
		err = a.Commands.AssignUserManager.Handle(r.Context(), command.AssignUserManagerCommand{
			TenantID:     tenancy.ID(tid),
			MembershipID: mid,
			ManagerID:    managerID,
			Reason:       req.Reason,
			Actor:        query.AuthorityFrom(r.Context()),
		})
		writeUserResult(w, log, r, a, tenancy.ID(tid), mid, err)
	})
}

// ----- RemoveUserManager ----------------------------------------------------

func handleRemoveUserManager(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		mid, ok := parseUserIDPath(w, r)
		if !ok {
			return
		}
		err := a.Commands.RemoveUserManager.Handle(r.Context(), command.RemoveUserManagerCommand{
			TenantID:     tenancy.ID(tid),
			MembershipID: mid,
			Actor:        query.AuthorityFrom(r.Context()),
		})
		writeUserResult(w, log, r, a, tenancy.ID(tid), mid, err)
	})
}

// ----- TransferReports ------------------------------------------------------

// handleTransferReports is POST /api/v1/users/{userId}/reports/transfer (ADR 0076 L8): the
// one call that moves every direct report of a leaver to a new manager. It answers its own
// envelope (who moved, who was skipped and why), not the member: ADR 0074 section 4.
func handleTransferReports(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		from, ok := parseUserIDPath(w, r)
		if !ok {
			return
		}
		var req TransferReportsRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}
		var managerID memberid.ID
		if strings.TrimSpace(req.ManagerID) != "" {
			id, err := membership.ParseID(req.ManagerID)
			if err != nil {
				httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidManagerID, "manager_id must be a UUID")
				return
			}
			managerID = id
		}
		if strings.TrimSpace(req.Reason) == "" {
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodeReasonRequired, "reason is required")
			return
		}
		res, err := a.Commands.TransferReports.Handle(r.Context(), command.TransferReportsCommand{
			TenantID: tenancy.ID(tid), FromMembershipID: from, NewManagerID: managerID,
			Reason: req.Reason, Actor: query.AuthorityFrom(r.Context()),
		})
		if err != nil {
			writeUserMutationError(w, log, r, err)
			return
		}
		out := TransferReportsResponse{Moved: make([]string, 0, len(res.Moved)), Skipped: make([]SkippedReportDto, 0, len(res.Skipped))}
		for _, id := range res.Moved {
			out.Moved = append(out.Moved, id.String())
		}
		for _, s := range res.Skipped {
			out.Skipped = append(out.Skipped, SkippedReportDto{UserID: s.MembershipID.String(), Code: s.Code})
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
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
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		var req CreateUserRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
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
		callerMembership := memberid.ID(authn.ActorMembershipID(r.Context()))
		var managerID memberid.ID
		if strings.TrimSpace(req.ManagerID) != "" {
			id, perr := membership.ParseID(req.ManagerID)
			if perr != nil {
				httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidManagerID, "manager_id must be a UUID")
				return
			}
			managerID = id
		}
		out, err := a.Commands.CreateUser.Handle(r.Context(), command.CreateUserCommand{
			ManagerID:             managerID,
			ManagerReason:         req.ManagerReason,
			TenantID:              tenancy.ID(tid),
			Email:                 addr,
			Password:              req.Password,
			FirstName:             req.FirstName,
			LastName:              req.LastName,
			Mobile:                req.Mobile,
			CreatedByMembershipID: callerMembership,
			Actor:                 query.AuthorityFrom(r.Context()),
		})
		switch {
		case writeAuthorityError(w, err):
			return
		case writePasswordPolicyError(w, "password", err):
			return
		case writePasswordWorkRefusal(w, err):
			return
		case errors.Is(err, textlimit.ErrInvalid):
			writeTextRefusal(w, err)
			return
		case writeMobileRefusal(w, err):
			return
		case errors.Is(err, command.ErrStaffEmail):
			httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeStaffEmail,
				"this email belongs to LeadKart staff; a company cannot add it")
			return
		case errors.Is(err, command.ErrUserAlreadyMember):
			writeAlreadyMember(w, err)
			return
		case errors.Is(err, membership.ErrInvalid), errors.Is(err, person.ErrInvalid):
			// person.ErrInvalid: the new member's first or last name (the route's own code)
			writeInvalid(w, ErrCodeUserInvalid, err)
			return
		case err != nil:
			log.ErrorContext(r.Context(), "create user failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		answerUser(w, log, r, a, tenancy.ID(tid), out.MembershipID, http.StatusCreated, nil,
			func(d UserDto) CreateUserResponse {
				return CreateUserResponse{UserDto: d}
			})
	})
}

// ----- helpers --------------------------------------------------------------

// userAlreadyMemberProblem adds which membership refused the add, when it is known.
type userAlreadyMemberProblem struct {
	httpanswer.Problem
	MembershipID string `json:"membership_id,omitzero"`
	Status       string `json:"membership_status,omitzero"`
}

func writeAlreadyMember(w http.ResponseWriter, err error) {
	body := userAlreadyMemberProblem{Problem: httpanswer.NewProblem(http.StatusConflict, ErrCodeUserAlreadyMember,
		"this person is already a member of this company; reactivate them")}
	var already *command.AlreadyMemberError
	if errors.As(err, &already) {
		body.MembershipID, body.Status = already.Membership.ID.String(), already.Membership.Status.String()
	}
	httpanswer.WriteJSON(w, http.StatusConflict, body)
}

// writeTextRefusal answers 422 with the text refusal's own code: "<field>_too_long" for a text
// over its limit, "<field>_invalid_characters" for one holding U+0000.
func writeTextRefusal(w http.ResponseWriter, err error) {
	te, _ := textlimit.Of(err)
	httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, te.Code(), te.Error())
}

func parseUserIDPath(w http.ResponseWriter, r *http.Request) (memberid.ID, bool) {
	id, ok := authn.CanonicalID(r.PathValue("userId"))
	if !ok {
		httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidUserID,
			"userId path parameter must be a UUID")
		return "", false
	}
	return memberid.ID(id), true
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
	case errors.Is(err, textlimit.ErrInvalid):
		writeTextRefusal(w, err)
	case errors.Is(err, command.ErrRoleNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeRoleNotFound, "")
	case errors.Is(err, membership.ErrNotFound),
		errors.Is(err, command.ErrUserNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeUserNotFound, "")
	case writeMobileRefusal(w, err):
		// lane OW: a bad or taken mobile, under the field `mobile`.
	case errors.Is(err, membership.ErrLeft):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeUserLeft, "this member has left; reactivate them")
	case errors.Is(err, membership.ErrInvalid):
		writeInvalid(w, ErrCodeUserInvalid, err)
	case errors.Is(err, person.ErrInvalid):
		// the erasure reason is blank after trimming; the message names the rule,
		// never the person's data
		writeInvalid(w, ErrCodePersonInvalid, err)
	default:
		log.ErrorContext(r.Context(), "user mutation failed", "err", err)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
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

		JoinedOn:       dateOnlyOrEmpty(v.JoinedOn),
		EmploymentType: v.EmploymentType,

		TenantDisplayName: v.TenantDisplayName,
		TenantSlug:        v.TenantSlug,
	}
}

func dateOnlyOrEmpty(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.DateOnly)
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

// ----- GetReportingHistory --------------------------------------------------

// handleGetReportingHistory serves GET /api/v1/users/{userId}/reporting-history (ADR 0076 L12):
// every manager change of the member, newest first, keyset-paged. The route is gated by
// identity.users.view or the member themself (the GET /users/{userId} gate). A leaver's history
// stays readable. Platform staff show as by_support, never by name.
func handleGetReportingHistory(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		id, ok := parseUserIDPath(w, r)
		if !ok {
			return
		}
		cursor, pageSize, ok := parsePaginationParams(w, r, pagination.BindTenant(pagination.ListIdentityReportingHistory, tid))
		if !ok {
			return
		}
		page, err := a.Queries.GetReportingHistory.Handle(r.Context(), query.GetReportingHistoryQuery{
			TenantID: tenancy.ID(tid), MembershipID: id, Cursor: cursor, PageSize: pageSize})
		if err != nil {
			writeUserReadError(w, log, r, err)
			return
		}
		out := ListReportingHistoryResponse{Changes: make([]ReportingChangeDto, 0, len(page.Items)), HasMore: page.HasMore, NextCursor: page.NextCursor}
		for _, v := range page.Items {
			out.Changes = append(out.Changes, ReportingChangeDto{
				ID: v.ID, PreviousManagerID: v.PreviousManagerID, ManagerID: v.ManagerID, ChangedBy: v.ChangedBy,
				BySupport: v.BySupport, Reason: v.Reason, BatchID: v.BatchID, ChangedAt: v.ChangedAt,
			})
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

// ----- ResolveMemberNames ---------------------------------------------------

// handleMemberNames serves GET /api/v1/users/names?ids=a,b,c (ADR 0076 V11): names for attribution,
// inactive members included. ids is a comma-separated list or the parameter repeated; at most 100.
func handleMemberNames(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		var asked []memberid.ID
		for _, raw := range r.URL.Query()["ids"] {
			for part := range strings.SplitSeq(raw, ",") {
				part = strings.TrimSpace(part)
				if part == "" {
					continue
				}
				id, ok := authn.CanonicalID(part)
				if !ok {
					httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidIDs, "every entry of ids must be a UUID")
					return
				}
				asked = append(asked, memberid.ID(id))
			}
		}
		names, err := a.Queries.ResolveMemberNames.Handle(r.Context(), query.ResolveMemberNamesQuery{TenantID: tenancy.ID(tid), IDs: asked})
		switch {
		case errors.Is(err, query.ErrNoMemberIDs):
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeIDsRequired, "ids is required")
			return
		case errors.Is(err, query.ErrTooManyMemberIDs):
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeTooManyIDs, "ids takes at most 100 ids")
			return
		case err != nil:
			log.ErrorContext(r.Context(), "member names failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		out := MemberNamesResponse{Names: make([]MemberNameDto, 0, len(names))}
		for _, n := range names {
			out.Names = append(out.Names, MemberNameDto{ID: n.ID, DisplayName: n.DisplayName, Status: n.Status})
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

// ----- SearchMembers --------------------------------------------------------

// searchPurpose is what the member picker is for: it decides the permission the caller must hold and
// who they may pick (ADR 0076 W5).
type searchPurpose struct {
	assign  []string // the caller must hold one of these
	forTask bool
	reach   func(context.Context) (leadscope.Input, bool)
}

// searchPurposes keys the picker's ?for= values: leads (the default) and tasks.
func searchPurposes() map[string]searchPurpose {
	leads, tasks := permission.IdentityPermissions.Crm.Leads, permission.IdentityPermissions.Tasks.WorkItems
	return map[string]searchPurpose{
		"leads": {assign: []string{leads.Assign}, reach: func(ctx context.Context) (leadscope.Input, bool) {
			return authn.LeadScopeInput(ctx, leadscope.Perms{ReadAll: leads.ReadAll, ReadTeam: leads.ReadTeam})
		}},
		"tasks": {assign: []string{tasks.Manage, tasks.Reassign}, forTask: true, reach: authn.TaskTargetInput},
	}
}

// handleSearchMembers serves GET /api/v1/users/search?q=&limit=&for= — the member picker of
// assignment. The route's gate is "crm.leads.assign or tasks.work_items.manage or reassign"; ?for= (leads, the
// default, or tasks) names what is being given, the caller must hold THAT kind's permission (403
// otherwise), and the result is bounded to who the caller may assign that kind of work to: the scope
// for leads, the task target rule for tasks (ADR 0076 W5). The search is scoped to the caller's effective tenant and returns
// display names and designations only.
func handleSearchMembers(log *slog.Logger, a app.Application) http.Handler {
	purposes := searchPurposes()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		purpose, known := purposes[cmp.Or(r.URL.Query().Get("for"), "leads")]
		if !known {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidSearchPurpose, "for must be leads or tasks")
			return
		}
		may := func(p string) bool { return authn.Satisfies(r.Context(), p) }
		if !slices.ContainsFunc(purpose.assign, may) {
			httpanswer.WriteProblem(w, http.StatusForbidden, ErrCodeForbidden, "")
			return
		}
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if limit > 0 {
			limit = pagination.ClampPageSize(limit) // the query narrows it to its own cap
		}
		reach, _ := purpose.reach(r.Context())
		hits, err := a.Queries.SearchMembers.Handle(r.Context(), query.SearchMembersQuery{
			TenantID: tenancy.ID(tid), Q: r.URL.Query().Get("q"), Limit: limit, Reach: reach, ForTask: purpose.forTask})
		switch {
		case errors.Is(err, query.ErrMemberSearchQueryTooShort):
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeSearchQueryTooShort, "q must be at least 2 characters")
			return
		case errors.Is(err, query.ErrMemberSearchQueryTooLong):
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeSearchQueryTooLong, "q must be at most 100 characters")
			return
		case err != nil:
			log.ErrorContext(r.Context(), "member search failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		out := SearchMembersResponse{Members: make([]MemberHitDto, 0, len(hits))}
		for _, h := range hits {
			out.Members = append(out.Members, MemberHitDto{MembershipID: h.MembershipID, DisplayName: h.DisplayName, Designation: h.Designation, Status: h.Status})
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

// mobileFor is the member's mobile as this caller may read it: the member's own, or any member's
// for a caller who may manage the team (identity.users.update); "" for anyone else (lane OW). The
// member picker and every other company never carry it.
func mobileFor(ctx context.Context, v query.UserView) string {
	if authn.MaySelfOrSatisfy(ctx, v.MembershipID, permission.IdentityPermissions.Users.Update) {
		return v.Mobile
	}
	return ""
}

// writeMobileRefusal answers a refused member mobile (lane OW) and reports whether it did: not an
// Indian mobile number is 422 validation_failed, another current member's is 409 mobile_taken, both
// under the field `mobile` and never echoing the number.
func writeMobileRefusal(w http.ResponseWriter, err error) bool {
	switch {
	case errors.Is(err, membership.ErrMobileInvalid):
		writeFieldInvalid(w, "mobile", FieldCodeInvalidPhone)
	case errors.Is(err, membership.ErrMobileTaken):
		httpanswer.WriteFieldProblem(w, http.StatusConflict, ErrCodeMobileTaken,
			"another member of this company has this mobile", map[string][]string{"mobile": {ErrCodeMobileTaken}})
	default:
		return false
	}
	return true
}
