//go:build integration

package hosttest

import (
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
)

// atkBelowTheTier are the personas below the Administrator tier.
var AtkBelowTheTier = []string{"senior", "sales", "hr", "lead", "custom", "exec", "exec2", "norole"}

// plantStaleAddUsers writes identity.users.create where only data from before the
// ruling could have put it: an override on every persona below the tier and in
// the custom role's permission set. It writes the rows directly, not through the
// routes (which now refuse it).
func (w *AttackWorld) plantStaleAddUsers(t *testing.T) {
	t.Helper()
	create := permission.IdentityPermissions.Users.Create
	for _, key := range AtkBelowTheTier {
		identitytest.GrantOverride(t.Context(), t, w.F.Pool, tenancy.ID(w.Owner.TenantID), w.Who[key].MembershipID, create, "granted")
	}
	identitytest.AddRolePermission(t.Context(), t, w.F.Pool, w.Roles[CustomRoleName], create)
}
