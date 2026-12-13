package authority

import "fmt"

// MaySetMobile decides whether the actor may set or clear member t's mobile (owner decision 2026-12-14,
// lane OW): a member's mobile names them as the owner of the company's imported customers, so it is
// set by the member themself, for their own, or by someone at the Administrator tier (or platform
// staff: a super user, an operator in the company, an impersonation session, which is Admin-equivalent)
// who may act on t ([Actor.MayActOn]: rank, same company). Anyone else who may edit t's profile (a
// manager over a report) is refused with [ErrAdminTierOnly].
func (a Actor) MaySetMobile(t Member) error {
	if a.valid && t.valid && t.id == a.membershipID {
		return nil
	}
	if err := a.MayActOn(t); err != nil {
		return err
	}
	if a.superUser || a.exemptOperatorIn(t.tenantID) || a.atAdminTier() {
		return nil
	}
	return fmt.Errorf("%w: rank %d may not set another member's mobile", ErrAdminTierOnly, a.Rank())
}
