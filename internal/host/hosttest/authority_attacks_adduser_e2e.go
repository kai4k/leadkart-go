//go:build integration

package hosttest

import (
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/ids"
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

// plantStalePendingRequest stores a pending request for identity.users.create by a
// member below the tier, as one submitted before the ruling would be.
func (w *AttackWorld) PlantStalePendingRequest(t *testing.T, who string) string {
	t.Helper()
	id := ids.NewV7().String()
	identitytest.SeedPendingPermissionRequest(t.Context(), t, w.F.Pool, id, tenancy.ID(w.Owner.TenantID), w.Who[who].MembershipID,
		permission.IdentityPermissions.Users.Create, 7, "stored before the owner ruling of 2026-11-21")
	w.watched = append(w.watched, id)
	return id
}
