package authority

import "github.com/leadkart/leadkart-go/internal/common/errs"

// ErrNoAuthority is a zero, cross-tenant or otherwise unauthorised actor. Sentinels (ADR 0069) are mapped to one wire code each by the HTTP port; wrap with fmt.Errorf("%w: detail", ErrX).
var ErrNoAuthority = errs.New(errs.KindPermissionDenied, "authority", "no authority for this action")

// ErrInsufficientRank is returned when the actor does not outrank the target member or role.
var ErrInsufficientRank = errs.New(errs.KindPermissionDenied, "authority", "insufficient rank")

// ErrGrantExceedsAuthority is returned when the actor would confer or remove a permission it may not.
var ErrGrantExceedsAuthority = errs.New(errs.KindPermissionDenied, "authority", "grant exceeds the caller's authority")

// ErrSelfTarget is returned when the actor targets its own roles, permissions, status or manager.
var ErrSelfTarget = errs.New(errs.KindPermissionDenied, "authority", "callers cannot change their own roles, permissions, status or manager")

// ErrImpersonationNotAllowed is returned when the action is refused during an impersonation session.
var ErrImpersonationNotAllowed = errs.New(errs.KindPermissionDenied, "authority", "not available during an impersonation session")

// ErrNotApprover is returned when the actor is not an eligible approver for the request.
var ErrNotApprover = errs.New(errs.KindPermissionDenied, "authority", "caller is not an eligible approver for this request")

// ErrLastOwnerProtected is returned when the tenant would be left without an active owner.
var ErrLastOwnerProtected = errs.New(errs.KindConflict, "authority", "the tenant's last active owner cannot be deactivated or demoted")

// ErrOwnerProtected is returned when tenant.admin may not be revoked from an owner.
var ErrOwnerProtected = errs.New(errs.KindConflict, "authority", "tenant.admin cannot be revoked from an owner")

// ErrManagerNotEligible is returned when the proposed manager has left, cannot act, or is not more
// senior than the subordinate (a switched-off manager is eligible, ADR 0079).
var ErrManagerNotEligible = errs.New(errs.KindInvalidInput, "authority", "manager must be a member still with the company, more senior than the subordinate")

// ErrRoleParentNotEligible is returned when the proposed parent role is not more senior than its child.
var ErrRoleParentNotEligible = errs.New(errs.KindInvalidInput, "authority", "a parent role must be more senior than its child")

// ErrOwnershipAuthorityRequired is returned when a cross-tenant operator under the operator exemption (R3) tries to change who OWNS a customer tenant (the Company Owner role, tenant.admin, an owner's status) without platform.tenants.ownership.
var ErrOwnershipAuthorityRequired = errs.New(errs.KindPermissionDenied, "authority", "changing a tenant's ownership from outside it needs platform.tenants.ownership")

// ErrRoleLevelBreaksReporting is returned when re-levelling a role would leave one of its active holders not strictly junior to their manager, or a direct report of a holder not strictly junior to the holder.
var ErrRoleLevelBreaksReporting = errs.New(errs.KindInvalidInput, "authority", "the new role level would break a reporting line: a member must stay strictly junior to their manager")

// ErrAdminTierOnly is returned when a permission that only the Administrator tier or above may hold (see [AdminTierOnlyPermissions]) would be held or conferred below that tier, or when a caller below that tier uses it. Owner ruling 2026-11-21: only the Company Owner and Administrator tier, and platform operators, may add users.
var ErrAdminTierOnly = errs.New(errs.KindPermissionDenied, "authority", "this permission is held only at the Administrator tier or above")
