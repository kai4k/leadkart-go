package ports

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/common/leadscope"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/tasks/app"
	"github.com/leadkart/leadkart-go/internal/tasks/app/command"
	"github.com/leadkart/leadkart-go/internal/tasks/app/query"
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
		httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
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

// visibilityOf is the scope as a command takes it (ADR 0076 W8): nil for the whole company,
// otherwise the members whose work items the caller sees, plus those the caller assigned.
func visibilityOf(scope leadscope.Scope, caller string) *command.Visibility {
	if scope.Unrestricted() {
		return nil
	}
	by, _ := authn.CanonicalID(caller)
	return &command.Visibility{Members: scope.Members(), AssignedBy: by}
}

// targetsOr500 resolves whom the caller may give a task to (ADR 0076 W5); when it cannot, it logs at
// ERROR, answers 500 and returns ok false.
func targetsOr500(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application) (leadscope.Scope, bool) {
	in, _ := authn.TaskTargetInput(r.Context())
	tenantID, _ := authn.EffectiveTenantID(r.Context())
	targets, err := leadscope.TaskTargets(r.Context(), a.Team, tenancy.ID(tenantID), in.MembershipID, in.All)
	if err != nil {
		log.ErrorContext(r.Context(), "tasks: task targets unresolved", "err", err)
		httpanswer.WriteProblem(w, http.StatusInternalServerError, errCodeInternalError, "")
		return leadscope.Scope{}, false
	}
	return targets, true
}

// visibilityOr500 resolves the caller's scope into a command's Visibility; when the scope cannot
// be resolved it logs at ERROR, answers 500 and returns ok false.
func visibilityOr500(w http.ResponseWriter, r *http.Request, log *slog.Logger, a app.Application, caller string) (*command.Visibility, bool) {
	scope, ok := scopeOr500(w, r, log, a)
	if !ok {
		return nil, false
	}
	return visibilityOf(scope, caller), true
}

// visible is the single-work-item rule: a work item is owned by the member it is assigned to, and
// the member who assigned it (ADR 0076 section 2.3, "assigned by me") and its reviewer see it too.
func visible(scope leadscope.Scope, caller string, v query.WorkItemView) bool {
	if scope.Allows(v.AssignedToMembershipID) {
		return true
	}
	c, ok := authn.CanonicalID(caller)
	return ok && (c == v.AssignedByMembershipID || c == v.ReviewerMembershipID)
}
