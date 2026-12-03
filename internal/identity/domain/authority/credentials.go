package authority

import (
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/errs"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrCredentialsStaffOnly means the member's sign-in (email, password) is changed, and their
// email-change request decided, only by LeadKart staff (ADR 0078): a company owner or a
// super-admin member has nobody above them inside the company.
var ErrCredentialsStaffOnly = errs.New(errs.KindPermissionDenied, "authority", "only LeadKart staff may change this member's sign-in")

// StaffDecidesCredentials reports whether only LeadKart staff may change t's sign-in or
// decide t's email-change request: t is a company owner or a super-admin member (ADR 0078).
// Whether t's person also belongs to another company is the caller's fact, not the
// member's; the command decides it ([MayManageCredentials] never sees it).
func StaffDecidesCredentials(t Member) bool { return t.valid && (t.owner || t.superAdmin) }

// MayManageCredentialsIn is the half of [Actor.MayManageCredentials] that needs no target:
// may a change sign-ins in tenantID at all? A member of THAT company, not an impersonation
// session, holding identity.users.update (the member-management permission) at the
// Administrator tier or above ([ErrAdminTierOnly] below it, however the permission was
// granted). Commands ask it on the token's actor before they read anything about the
// target, spend an attempt or hash (review ACR-M1, ACR-M3).
func (a Actor) MayManageCredentialsIn(tenantID tenant.ID) error {
	switch {
	case !a.valid:
		return ErrNoAuthority
	case a.impersonation:
		return ErrImpersonationNotAllowed
	case !sameTenant(tenantID, a.tenantID):
		return ErrNoAuthority
	case !a.holds(permission.IdentityPermissions.Users.Update, tenantID):
		return fmt.Errorf("%w: needs %s", ErrNoAuthority, permission.IdentityPermissions.Users.Update)
	case !a.atAdminTier():
		return fmt.Errorf("%w: rank %d may not change a member's sign-in", ErrAdminTierOnly, a.Rank())
	}
	return nil
}

// MayManageCredentials — ADR 0078: may a, from inside its own company, change member t's
// sign-in (a direct email edit, an admin password reset) or decide t's email-change
// request? [Actor.MayManageCredentialsIn] (the same company, not impersonating, the
// member-management permission at the Administrator tier), never t itself, never an owner
// or a super-admin member (staff only: [ErrCredentialsStaffOnly]), never a colleague of
// the platform tenant unless a is a super user (another staff member's sign-in is a super
// user's, as on the platform surface), and a strictly outranks t. No exemption: an
// operator acts through the platform surface ([Actor.MayManageCredentialsAsStaff]). The
// person-level rule (t's person is active in no other company) is the command's.
func (a Actor) MayManageCredentials(t Member) error {
	if !t.valid {
		return ErrNoAuthority
	}
	if err := a.MayManageCredentialsIn(t.tenantID); err != nil {
		return err
	}
	switch {
	case t.id == a.membershipID:
		return ErrSelfTarget
	case a.inPlatformTenant(t.tenantID) && !a.superUser:
		return fmt.Errorf("%w: only a super user may change the sign-in of LeadKart staff", ErrInsufficientRank)
	case StaffDecidesCredentials(t):
		return ErrCredentialsStaffOnly
	case a.outranks(t.rank):
		return nil
	}
	return fmt.Errorf("%w: rank %d may not change the sign-in of a member of rank %d", ErrInsufficientRank, a.Rank(), t.rank)
}

// MayDecideEmailChangesAsStaff reports whether a may work the platform queue of
// email-change requests at all (the Home's pre-check): a super user, or a slug-anchored
// platform operator holding platform.users.manage, not impersonating, with the person
// behind the call known ([Actor.MayManageCredentialsAsStaff] decides each request).
func (a Actor) MayDecideEmailChangesAsStaff() bool {
	if !a.valid || a.impersonation || a.personID.IsZero() {
		return false
	}
	return a.superUser || (a.platformOperator && a.hasOwn(permission.IdentityPermissions.Platform.UsersManage))
}

// MayManageCredentialsAsStaff — ADR 0078: may LeadKart staff change the sign-in of the
// person target, or decide their email-change request, through the platform surface? Only
// a slug-anchored platform operator or a super user, never under impersonation, never on
// their own person; a target who is LeadKart staff themself (an active member of the
// platform tenant) only by a super user. The route requires platform.users.manage.
func (a Actor) MayManageCredentialsAsStaff(target person.ID, targetIsStaff bool) error {
	switch {
	case !a.valid || target.IsZero() || a.personID.IsZero():
		return ErrNoAuthority // fail closed: the self rule needs the person behind the call
	case a.impersonation:
		return ErrImpersonationNotAllowed
	case !a.platformOperator && !a.superUser:
		return ErrNoAuthority
	case target == a.personID:
		return ErrSelfTarget
	case targetIsStaff && !a.superUser:
		return fmt.Errorf("%w: only a super user may change the sign-in of LeadKart staff", ErrInsufficientRank)
	}
	return nil
}
