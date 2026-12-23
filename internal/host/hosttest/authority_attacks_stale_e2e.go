//go:build integration

package hosttest

import (
	"testing"
)

// spawn makes a fresh member of the world's tenant with a role and the identity
// route permissions, and logs it in. The token is untouched (cache cold).
func (w *AttackWorld) Spawn(t *testing.T, prefix, roleID string) (CreatedMember, string) {
	t.Helper()
	m := w.F.CreateMember(t, w.Owner, prefix)
	w.F.AssignRole(t, w.Owner.AccessToken, m.MembershipID, roleID)
	w.F.GrantOverrides(t, w.Owner.AccessToken, m.MembershipID, AtkRoutePerms(), nil)
	return m, w.F.LoginToken(t, m.Email, m.Password)
}
