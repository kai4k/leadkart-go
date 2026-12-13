package ports

import (
	"errors"
	"net/http"

	"github.com/leadkart/leadkart-go/internal/common/httpanswer"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

// writeAuthorityError maps ADR 0069 policy errors to the wire; the ONE
// translation every authority-changing route shares. Returns false when err is
// none of them (the caller continues with its own mapping). Messages are fixed
// strings: the policy's own wording names ranks and members and is not for
// clients.
func writeAuthorityError(w http.ResponseWriter, err error) bool {
	if writeRetryConflict(w, err) {
		return true
	}
	switch {
	case errors.Is(err, authority.ErrSelfTarget):
		httpanswer.WriteProblem(w, http.StatusForbidden, ErrCodeSelfModificationForbidden, "callers cannot change their own roles, permissions, status or manager")
	case errors.Is(err, authority.ErrInsufficientRank):
		httpanswer.WriteProblem(w, http.StatusForbidden, ErrCodeInsufficientRank, "the caller does not outrank the target")
	case errors.Is(err, authority.ErrGrantExceedsAuthority):
		httpanswer.WriteProblem(w, http.StatusForbidden, ErrCodeGrantExceedsAuthority, "the change confers or removes a permission beyond the caller's authority")
	case errors.Is(err, authority.ErrAdminTierOnly):
		httpanswer.WriteProblem(w, http.StatusForbidden, ErrCodeAdminTierRequired, "only the Company Owner and Administrator tier, and platform operators, may add users; this permission cannot be held, requested or conferred below that tier")
	case errors.Is(err, authority.ErrOwnershipAuthorityRequired):
		httpanswer.WriteProblem(w, http.StatusForbidden, ErrCodeOwnershipAuthorityRequired, "changing a tenant's ownership from outside it needs platform.tenants.ownership")
	case errors.Is(err, authority.ErrImpersonationNotAllowed):
		httpanswer.WriteProblem(w, http.StatusForbidden, ErrCodeImpersonationNotAllowed, "not available during an impersonation session")
	case errors.Is(err, authority.ErrNoAuthority), errors.Is(err, authority.ErrNotApprover):
		// ErrNotApprover never reaches the wire from approve or deny (a caller who may
		// not decide is answered 404 before the policy is asked about authority); if
		// it ever did, it is the generic refusal, not a code of its own.
		httpanswer.WriteProblem(w, http.StatusForbidden, ErrCodeForbidden, "")
	case errors.Is(err, authority.ErrLastOwnerProtected):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeLastOwnerProtected, "the tenant's last active owner cannot be deactivated or demoted")
	case errors.Is(err, authority.ErrOwnerProtected):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeOwnerProtected, "tenant.admin cannot be revoked from an owner")
	case errors.Is(err, command.ErrHandoverAssigneeLacksPermission):
		httpanswer.WriteFieldProblem(w, http.StatusUnprocessableEntity, ErrCodeAssigneeNotEligible,
			"the member to hand the work to cannot work both leads and tasks",
			map[string][]string{"handover.work.membership_id": {"lacks_permission"}})
	case errors.Is(err, command.ErrHandoverAssigneeNotEligible):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodeAssigneeNotEligible, "the member to hand the work to must be a current member of this company (active or switched off) other than the leaver")
	case errors.Is(err, authority.ErrManagerNotEligible):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodeManagerNotEligible, "the manager must be a member of this tenant who has not left, more senior than the member, and the reporting line must not form a cycle")
	case errors.Is(err, authority.ErrRoleLevelBreaksReporting):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodeRoleLevelBreaksReporting, "the new level would leave a member not strictly junior to their manager, or a direct report not strictly junior to them")
	case errors.Is(err, authority.ErrRoleParentNotEligible):
		httpanswer.WriteProblem(w, http.StatusUnprocessableEntity, ErrCodeRoleParentNotEligible, "a parent role must be more senior than its child")
	case errors.Is(err, role.ErrSystemDefault):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeRoleSystemDefault, "system-default roles cannot be changed")
	case errors.Is(err, role.ErrInactive):
		// An inactive role is readable but confers nothing, takes no holder and cannot be edited
		// (ADR 0073); reactivate it first.
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeRoleInactive, "the role is inactive; reactivate it first")
	default:
		return false
	}
	return true
}

// writeRetryConflict answers the 409s a client retries as they are: the change met another
// write on the same people at the same moment (fix round 1: a deadlock the database broke is
// write_conflict). Returns false when err is none of them.
func writeRetryConflict(w http.ResponseWriter, err error) bool {
	switch {
	case errors.Is(err, command.ErrPersonMembershipsChanging):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodePersonMembershipsChanging, "the person's memberships changed while the change was checked; retry")
	case errors.Is(err, command.ErrWriteConflict):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeWriteConflict, "a concurrent change conflicted with this one; retry")
	case errors.Is(err, command.ErrMemberRolesInconsistent):
		httpanswer.WriteProblem(w, http.StatusConflict, ErrCodeMemberRolesInconsistent, "the member's assigned roles cannot be loaded consistently")
	default:
		return false
	}
	return true
}
