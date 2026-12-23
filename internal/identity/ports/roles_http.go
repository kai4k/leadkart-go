package ports

import (
	"context"
	"encoding/json"
	"errors"
	identityquery "github.com/leadkart/leadkart-go/internal/identity/app/query"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/humantext"
	"github.com/leadkart/leadkart-go/internal/common/lifecycle"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/rolehierarchy"
)

// ----- GetRole --------------------------------------------------------------

func handleGetRole(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		id, ok := parseRoleIDPath(w, r)
		if !ok {
			return
		}
		dto, err := readRoleDto(r.Context(), a, tenancy.ID(tid), id)
		switch {
		case errors.Is(err, role.ErrNotFound):
			httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeRoleNotFound, "")
			return
		case err != nil:
			log.ErrorContext(r.Context(), "get role failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, dto)
	})
}

// readRoleDto is the single-role read shared by GET /roles/{id} and every role
// write's answer (ADR 0074).
func readRoleDto(ctx context.Context, a app.Application, tid tenancy.ID, id role.ID) (RoleDto, error) {
	view, err := a.Queries.GetRole.Handle(ctx, query.GetRoleQuery{TenantID: tid, RoleID: id})
	if err != nil {
		return RoleDto{}, err
	}
	dto := projectRoleViewToDto(view)
	if authn.Satisfies(ctx, permission.IdentityPermissions.Users.View) { // the roster rule, as addMemberCounts
		n, err := a.Queries.CountRoleHolders.HandleOne(ctx, tid, id) // this role's holders only (RG2-M12)
		if err != nil {
			return RoleDto{}, err
		}
		dto.MemberCount = &n
	}
	return dto, nil
}

// addMemberCounts sets MemberCount on each role for a caller who may read the roster (C4-1: the
// roster rule, identity.users.view); to anyone else it leaves the field absent and reads nothing.
// One grouped read serves any number of roles.
func addMemberCounts(ctx context.Context, a app.Application, tid tenancy.ID, dtos ...*RoleDto) error {
	if len(dtos) == 0 || !authn.Satisfies(ctx, permission.IdentityPermissions.Users.View) {
		return nil
	}
	counts, err := a.Queries.CountRoleHolders.Handle(ctx, tid)
	if err != nil {
		return err
	}
	for _, d := range dtos {
		n := counts[role.ID(d.ID)]
		d.MemberCount = &n
	}
	return nil
}

// answerRole is the shared answer for a role write (ADR 0074): the role as GET
// /roles/{id} returns it, to a caller who holds roles.view. status is 200 or 201.
func answerRole(w http.ResponseWriter, log *slog.Logger, r *http.Request, a app.Application, tid tenancy.ID, id role.ID, status int, err error) {
	httpanswer.Answer(w, r, httpanswer.Mutation[RoleDto]{
		Log: log, What: "read role after write", Status: status, CreatedID: id.String(), Err: err,
		MapErr: func(w http.ResponseWriter, err error) { writeRoleMutationError(w, log, r, err) },
		MayRead: func(ctx context.Context) bool {
			return authn.Satisfies(ctx, permission.IdentityPermissions.Roles.View)
		},
		Read: func(ctx context.Context) (RoleDto, error) {
			return readRoleDto(ctx, a, tid, id)
		},
		Hidden:    func(err error) bool { return errors.Is(err, role.ErrNotFound) },
		WriteJSON: httpanswer.WriteJSON,
	})
}

// ----- ListRoles ------------------------------------------------------------

func handleListRoles(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		status, ok := lifecycle.ParseStatusFilter(r.URL.Query().Get("status"))
		if !ok {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidStatusFilter,
				"status must be one of active, inactive, all")
			return
		}
		size, ok := httpanswer.PageSize(w, r.URL.Query().Get("page_size"))
		if !ok {
			return
		}
		res, err := a.Queries.ListRoles.Handle(r.Context(), query.ListRolesQuery{
			TenantID: tenancy.ID(tid),
			Status:   status,
		})
		if err != nil {
			log.ErrorContext(r.Context(), "list roles failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		counts := res.Counts
		page := pagination.FirstPage(res.Roles, size)
		out := ListRolesResponse{Roles: make([]RoleDto, 0, len(page.Items)), HasMore: page.HasMore, StatusCounts: &counts}
		for _, v := range page.Items {
			out.Roles = append(out.Roles, projectRoleViewToDto(v))
		}
		counted := make([]*RoleDto, len(out.Roles))
		for i := range out.Roles {
			counted[i] = &out.Roles[i]
		}
		if err := addMemberCounts(r.Context(), a, tenancy.ID(tid), counted...); err != nil {
			log.ErrorContext(r.Context(), "count role holders failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		httpanswer.WriteJSON(w, http.StatusOK, out)
	})
}

// ----- CreateRole -----------------------------------------------------------

func handleCreateRole(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		var req CreateRoleRequest
		if !decodeFullBody(w, r, &req) {
			return
		}
		if !validRoleLevel(w, req.HierarchyLevel) {
			return
		}
		var parent role.ID
		if req.ParentRoleID != "" {
			canon, ok := authn.CanonicalID(req.ParentRoleID)
			if !ok {
				httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidRoleID,
					"parent_role_id must be a UUID")
				return
			}
			parent = role.ID(canon)
		}
		actor := actorMembershipFromContext(r)
		out, err := a.Commands.CreateRole.Handle(r.Context(), command.CreateRoleCommand{
			TenantID:          tenancy.ID(tid),
			Name:              req.Name,
			HierarchyLevel:    req.HierarchyLevel,
			ParentRoleID:      parent,
			ActorMembershipID: actor,
			Actor:             identityquery.AuthorityFrom(r.Context()),
		})
		switch {
		case writeAuthorityError(w, err):
			return
		case errors.Is(err, command.ErrRoleNameTaken):
			httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeRoleNameTaken,
				"a role with this name already exists")
			return
		case errors.Is(err, rolehierarchy.ErrCycle):
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodeRoleHierarchyCycle,
				"parent_role_id creates a cycle in the role hierarchy")
			return
		case errors.Is(err, rolehierarchy.ErrCrossTenant):
			httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodeRoleHierarchyCrossTenant,
				"parent_role_id belongs to a different tenant")
			return
		case errors.Is(err, rolehierarchy.ErrSelfReference):
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeRoleHierarchySelfReference,
				"a role cannot be its own parent")
			return
		case errors.Is(err, rolehierarchy.ErrEdgeAlreadyExists):
			httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeRoleHierarchyEdgeExists,
				"role already has an active parent edge")
			return
		case errors.Is(err, role.ErrInvalid):
			writeInvalid(w, ErrCodeRoleInvalid, err)
			return
		case err != nil:
			log.ErrorContext(r.Context(), "create role failed", "err", err)
			httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
			return
		}
		answerRole(w, log, r, a, tenancy.ID(tid), out.RoleID, http.StatusCreated, nil)
	})
}

// ----- SetRoleParent (ADR 0058 — Wave 9.4) ----------------------------------

func handleSetRoleParent(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		id, ok := parseRoleIDPath(w, r)
		if !ok {
			return
		}
		var req SetRoleParentRequest
		if !decodeFullBody(w, r, &req) {
			return
		}
		var newParent role.ID
		if req.ParentRoleID != nil && *req.ParentRoleID != "" {
			parentID, pok := authn.CanonicalID(*req.ParentRoleID)
			if !pok {
				httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidRoleID,
					"parent_role_id must be a UUID or null")
				return
			}
			newParent = role.ID(parentID)
		}
		actor := actorMembershipFromContext(r)
		err := a.Commands.SetRoleParent.Handle(r.Context(), command.SetRoleParentCommand{
			TenantID:          tenancy.ID(tid),
			RoleID:            id,
			NewParentID:       newParent,
			ActorMembershipID: actor,
			Reason:            req.Reason,
			Actor:             identityquery.AuthorityFrom(r.Context()),
		})
		writeRoleResult(w, log, r, a, tenancy.ID(tid), id, err)
	})
}

// ----- UpdateRole -----------------------------------------------------------

func handleUpdateRole(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := parseRoleIDPath(w, r)
		if !ok {
			return
		}
		var req UpdateRoleRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}
		if req.Name == "" && req.HierarchyLevel == nil {
			// {} , null or garbage: nothing the route recognises, so nothing to change.
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "the body must carry a name or a hierarchy_level")
			return
		}
		hl := -1
		if req.HierarchyLevel != nil {
			if !validRoleLevel(w, *req.HierarchyLevel) {
				return
			}
			hl = *req.HierarchyLevel
		}
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		err := a.Commands.UpdateRole.Handle(r.Context(), command.UpdateRoleCommand{
			TenantID:       tenancy.ID(tid),
			RoleID:         id,
			Name:           req.Name,
			HierarchyLevel: hl,
			Actor:          identityquery.AuthorityFrom(r.Context()),
		})
		writeRoleResult(w, log, r, a, tenancy.ID(tid), id, err)
	})
}

// ----- ReplaceRolePermissions -----------------------------------------------

func handleReplaceRolePermissions(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := parseRoleIDPath(w, r)
		if !ok {
			return
		}
		var req ReplaceRolePermissionsRequest
		// A missing or null "permissions" would decode to nil and clear the role;
		// an explicit [] is the only way to say "clear all".
		if !decodeFullBody(w, r, &req) {
			return
		}
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		err := a.Commands.ReplaceRolePermissions.Handle(r.Context(),
			command.ReplaceRolePermissionsCommand{
				TenantID:        tenancy.ID(tid),
				RoleID:          id,
				PermissionNames: req.Permissions,
				Actor:           identityquery.AuthorityFrom(r.Context()),
			})
		writeRoleResult(w, log, r, a, tenancy.ID(tid), id, err)
	})
}

// ----- GrantRolePermission --------------------------------------------------

func handleGrantRolePermission(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := parseRoleIDPath(w, r)
		if !ok {
			return
		}
		var req RolePermissionRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		err := a.Commands.GrantRolePermission.Handle(r.Context(),
			command.GrantRolePermissionCommand{
				TenantID:       tenancy.ID(tid),
				RoleID:         id,
				PermissionName: req.Permission,
				Actor:          identityquery.AuthorityFrom(r.Context()),
			})
		writeRoleResult(w, log, r, a, tenancy.ID(tid), id, err)
	})
}

// ----- RevokeRolePermission -------------------------------------------------

func handleRevokeRolePermission(log *slog.Logger, a app.Application) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := parseRoleIDPath(w, r)
		if !ok {
			return
		}
		var req RolePermissionRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidBody, "request body is not valid JSON")
			return
		}
		tid, ok := tenancy.FromContext(r.Context())
		if !ok || tid == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		err := a.Commands.RevokeRolePermission.Handle(r.Context(),
			command.RevokeRolePermissionCommand{
				TenantID:       tenancy.ID(tid),
				RoleID:         id,
				PermissionName: req.Permission,
				Actor:          identityquery.AuthorityFrom(r.Context()),
			})
		writeRoleResult(w, log, r, a, tenancy.ID(tid), id, err)
	})
}

// ----- Deactivate / reactivate a role (ADR 0073: a role is never deleted) -----

// handleChangeRoleStatus serves POST .../deactivate (reactivate=false) and .../reactivate
// (reactivate=true): 200 with the updated role, idempotent.
func handleChangeRoleStatus(log *slog.Logger, a app.Application, reactivate bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := parseRoleIDPath(w, r)
		if !ok {
			return
		}
		// ChangedBy comes from the JWT Subject claim: the caller's PersonID.
		c, claimsOk := authn.ClaimsFromContext(r.Context())
		if !claimsOk {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		tid, tidOk := tenancy.FromContext(r.Context())
		if !tidOk || tid == "" {
			httpanswer.WriteProblem(w, http.StatusUnauthorized, ErrCodeInvalidCredentials, "")
			return
		}
		cmd := command.ChangeRoleStatusCommand{
			TenantID:  tenancy.ID(tid),
			RoleID:    id,
			ChangedBy: c.Subject,
			Actor:     identityquery.AuthorityFrom(r.Context()),
		}
		var err error
		if reactivate {
			err = a.Commands.ReactivateRole.Handle(r.Context(), cmd)
		} else {
			err = a.Commands.DeactivateRole.Handle(r.Context(), cmd)
		}
		writeRoleResult(w, log, r, a, tenancy.ID(tid), id, err)
	})
}

// ----- helpers --------------------------------------------------------------

// validRoleLevel: a created or re-levelled role is in [1, 99] (0 is the Owner
// tier, reserved to system roles). Writes 422 role_invalid and returns false
// otherwise.
func validRoleLevel(w http.ResponseWriter, level int) bool {
	if level < role.HierarchyLevelOwner+1 || level > role.HierarchyLevelMax {
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodeRoleInvalid, "hierarchy_level must be between 1 and 99")
		return false
	}
	return true
}

func parseRoleIDPath(w http.ResponseWriter, r *http.Request) (role.ID, bool) {
	id, ok := authn.CanonicalID(r.PathValue("roleId"))
	if !ok {
		httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeInvalidRoleID,
			"roleId path parameter must be a UUID")
		return "", false
	}
	return role.ID(id), true
}

// actorMembershipFromContext extracts the caller's MembershipID from
// the JWT claims so command handlers can populate audit columns.
// Returns zero when no claims, an operator header scope (see authn.ActorMembershipID), OR no membership claim is present
// (system / bootstrap paths). HTTP callers under RequireFreshStamp
// always have one.
func actorMembershipFromContext(r *http.Request) memberid.ID {
	return memberid.ID(authn.ActorMembershipID(r.Context()))
}

// writeRoleResult answers an update of an existing role (see [answerRole]).
func writeRoleResult(w http.ResponseWriter, log *slog.Logger, r *http.Request, a app.Application, tid tenancy.ID, id role.ID, err error) {
	answerRole(w, log, r, a, tid, id, http.StatusOK, err)
}

// writeRoleMutationError maps a failed role write (err is never nil) to its HTTP refusal.
func writeRoleMutationError(w http.ResponseWriter, log *slog.Logger, r *http.Request, err error) {
	switch {
	case writeAuthorityError(w, err):
		// ADR 0069 policy refusal, written by the shared translator.
	case errors.Is(err, command.ErrRoleInUse):
		var inUse *command.RoleInUseError
		holders, active := 0, 0
		var names []string
		if errors.As(err, &inUse) {
			holders, active, names = inUse.Holders, inUse.ActiveHolders, inUse.HolderNames
		}
		msg := "the role is still held by " + strconv.Itoa(holders) + " member(s), " + strconv.Itoa(active) + " of them active; take it off them first"
		httpanswer.WriteJSON(w, http.StatusConflict, ErrorResponse{
			Type: httpanswer.ProblemType(ErrCodeRoleInUse), Title: http.StatusText(http.StatusConflict), Status: http.StatusConflict,
			Detail: msg, Error: ErrCodeRoleInUse, Message: msg,
			Errors:      map[string][]string{"active_holders": {strconv.Itoa(active)}},
			Holders:     &holders,
			HolderNames: names,
		})
	case errors.Is(err, command.ErrPermissionUnknown):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodePermissionUnknown, err.Error())
	case errors.Is(err, role.ErrNotFound),
		errors.Is(err, command.ErrRoleNotFound):
		httpanswer.WriteProblem(w, http.StatusNotFound, ErrCodeRoleNotFound, "")
	case errors.Is(err, role.ErrNameTaken),
		errors.Is(err, command.ErrRoleNameTaken):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeRoleNameTaken,
			"a role with this name already exists")
	case errors.Is(err, rolehierarchy.ErrCycle):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodeRoleHierarchyCycle,
			"parent_role_id creates a cycle in the role hierarchy")
	case errors.Is(err, rolehierarchy.ErrCrossTenant):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodeRoleHierarchyCrossTenant,
			"parent_role_id belongs to a different tenant")
	case errors.Is(err, rolehierarchy.ErrSelfReference):
		httpanswer.WriteProblem(w, http.StatusBadRequest, ErrCodeRoleHierarchySelfReference,
			"a role cannot be its own parent")
	case errors.Is(err, rolehierarchy.ErrEdgeAlreadyExists):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeRoleHierarchyEdgeExists,
			"role already has an active parent edge")
	case errors.Is(err, rolehierarchy.ErrInvalidReason) && errors.Is(err, humantext.ErrInvalidCharacters):
		writeInvalid(w, ErrCodeRoleHierarchyInvalidReason, err)
	case errors.Is(err, rolehierarchy.ErrInvalidReason):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodeRoleHierarchyInvalidReason,
			"reason must be 10-1024 characters when supplied")
	case errors.Is(err, role.ErrInvalid):
		writeInvalid(w, ErrCodeRoleInvalid, err)
	default:
		log.ErrorContext(r.Context(), "role mutation failed", "err", err)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, ErrCodeInternalError, "")
	}
}

func projectRoleViewToDto(v query.RoleView) RoleDto {
	return RoleDto{
		ID:              v.ID,
		TenantID:        v.TenantID,
		Name:            v.Name,
		IsSystemDefault: v.IsSystemDefault,
		IsSuperAdmin:    v.IsSuperAdmin,
		HierarchyLevel:  v.HierarchyLevel,
		Permissions:     v.Permissions,
		CreatedAt:       v.CreatedAt,
		ParentRoleID:    v.ParentRoleID,
		IsActive:        v.IsActive,
	}
}
