package authority

import "fmt"

// MaySetMobile decides whether the actor may set or clear member t's mobile (owner decision 2026-12-14,
// lane OW): a member's mobile names them as the owner of the company's imported customers, so it is
// set by the member themself, for their own, or by someone at the Administrator tier (or platform
// staff: a super user, an operator in the company, an impersonation session, which is Admin-equivalent)
// who may act on t ([Actor.MayActOn]: rank, same company). Anyone else who may edit t's profile (a
// manager over a report) is refused with [ErrAdminTierOnly].
//
// byAdmin says whether the number the actor sets is admin-set (lane OW round 1, review I-2): it comes
// from the actor's tier, never from self versus other, so an administrator's own number is admin-set and
// a member below the tier sets only an unvetted number of their own. It is false whenever err is not nil.
func (a Actor) MaySetMobile(t Member) (byAdmin bool, err error) {
	admin := a.superUser || a.exemptOperatorIn(t.tenantID) || a.atAdminTier()
	if a.valid && t.valid && t.id == a.membershipID {
		return admin, nil
	}
	if err := a.MayActOn(t); err != nil {
		return false, err
	}
	if !admin {
		return false, fmt.Errorf("%w: rank %d may not set another member's mobile", ErrAdminTierOnly, a.Rank())
	}
	return true, nil
}
