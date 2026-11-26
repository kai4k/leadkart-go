package ports

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports/authn"
	"github.com/leadkart/leadkart-go/internal/tasks/app"
	"github.com/leadkart/leadkart-go/internal/tasks/app/query"
	"github.com/leadkart/leadkart-go/internal/tasks/domain/workitem"
)

// noMember is a membership id no work item can carry: a restricted caller with no usable
// identity is scoped to it and so sees nothing, never everything.
const noMember = "00000000-0000-0000-0000-000000000000"

// resolveScope turns the caller's permissions into a work-item scope (ADR 0076 section 2.3): own
// (assigned to me), team (my reporting subtree, tasks.work_items.read_team) or all
// (tasks.work_items.read_all, tenant.admin, operator reach). The one resolver every Tasks handler
// uses; a scope that cannot be resolved is an error (the handlers answer 500), never an empty scope.
func resolveScope(ctx context.Context, a app.Application) (leadscope.Scope, error) {
	p := permission.IdentityPermissions.Tasks.WorkItems
	scope, err := authn.ResolveLeadScope(ctx, a.Team, leadscope.Perms{ReadAll: p.ReadAll, ReadTeam: p.ReadTeam})
	if err != nil {
		return leadscope.Scope{}, fmt.Errorf("tasks: resolve scope: %w", err)
	}
	return scope, nil
}

// scopeOr500 resolves the scope for a handler; when it cannot, it logs at ERROR, answers 500 and
// returns ok false.
func scopeOr500(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application) (leadscope.Scope, bool) {
	scope, err := resolveScope(r.Context(), a)
	if err != nil {
		log.ErrorContext(r.Context(), "tasks: scope unresolved", "err", err)
		writeError(w, http.StatusInternalServerError, errCodeInternalError, "")
		return leadscope.Scope{}, false
	}
	return scope, true
}

// scopeMembers is the scope as the list filter takes it: nil is the whole company; otherwise the
// members whose work items are visible (inactive members included, ADR 0076 H4).
func scopeMembers(scope leadscope.Scope) []string {
	if scope.Unrestricted() {
		return nil
	}
	if members := scope.Members(); len(members) > 0 {
		return members
	}
	return []string{noMember}
}

// visible is the single-work-item rule: a work item is owned by the member it is assigned to, and
// the member who assigned it keeps seeing it (ADR 0076 section 2.3, "assigned by me").
func visible(scope leadscope.Scope, caller string, v query.WorkItemView) bool {
	if scope.Allows(v.AssignedToMembershipID) {
		return true
	}
	c, ok := authn.CanonicalID(caller)
	return ok && c == v.AssignedByMembershipID
}

// requireInScope answers 404 work_item_not_found, exactly as for an unknown id, for a work item
// outside the caller's scope (ADR 0076 W1), so the write that follows never runs. It reports
// whether the handler may go on.
func requireInScope(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application, tid tenant.ID, id workitem.ID) bool {
	_, err := readWorkItemDto(r.Context(), a, tid, id)
	switch {
	case err == nil:
		return true
	case isNotFound(err):
		writeError(w, http.StatusNotFound, errCodeWorkItemNotFound, "")
	default:
		log.ErrorContext(r.Context(), "tasks: scope check", "err", err)
		writeError(w, http.StatusInternalServerError, errCodeInternalError, "")
	}
	return false
}
