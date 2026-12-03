package authority

import (
	"fmt"

	"github.com/leadkart/leadkart-go/internal/common/errs"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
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

// MayManageCredentials — ADR 0078: may a, from inside its own company, change member t's
// sign-in (a direct email edit, an admin password reset) or decide t's email-change
// request? The same company, never t itself, never under impersonation, never an owner or
// a super-admin member (staff only), a holds identity.users.update (the member-management
// permission), and a strictly outranks t: the approval rule of permission requests at the
// Administrator tier (ADR 0069 A6), with no exemption: an operator acts through the
// platform surface ([Actor.MayManageCredentialsAsStaff]). The person-level rule (every
// active membership of t's person is in a's company) is the command's.
func (a Actor) MayManageCredentials(t Member) error {
	switch {
	case !a.valid || !t.valid:
		return ErrNoAuthority
	case a.impersonation:
		return ErrImpersonationNotAllowed
	case t.id == a.membershipID:
		return ErrSelfTarget
	case !sameTenant(t.tenantID, a.tenantID):
		return ErrNoAuthority
	case !a.holds(permission.IdentityPermissions.Users.Update, t.tenantID):
		return fmt.Errorf("%w: needs %s", ErrNoAuthority, permission.IdentityPermissions.Users.Update)
	case StaffDecidesCredentials(t):
		return ErrCredentialsStaffOnly
	case a.outranks(t.rank):
		return nil
	}
	return fmt.Errorf("%w: rank %d may not change the sign-in of a member of rank %d", ErrInsufficientRank, a.Rank(), t.rank)
}

// MayManageCredentialsAsStaff — ADR 0078: may LeadKart staff change the sign-in of the
// person target, or decide their email-change request, through the platform surface? Only
// a slug-anchored platform operator or a super user, never under impersonation, never on
// their own person; a target who is LeadKart staff themself (an active member of the
// platform tenant) only by a super user. The route requires platform.users.manage.
func (a Actor) MayManageCredentialsAsStaff(target person.ID, targetIsStaff bool) error {
	switch {
	case !a.valid || target.IsZero():
		return ErrNoAuthority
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
