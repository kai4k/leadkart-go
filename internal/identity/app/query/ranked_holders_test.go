package query_test

import (
	"slices"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
)

func TestRankHolders_AppliesTheTokensRuleAndTheAuthorityRank(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)
	update := permission.FromConstant(permission.IdentityPermissions.Users.Update)
	approver := role.UnmarshalFromDB(role.Snapshot{Name: "Approver", HierarchyLevel: 30, IsActive: true, Permissions: []*permission.Permission{update}})
	plain := role.UnmarshalFromDB(role.Snapshot{Name: "Strayed", HierarchyLevel: 0, IsActive: true})
	switchedOff := role.UnmarshalFromDB(role.Snapshot{Name: "Old", HierarchyLevel: 10, Permissions: []*permission.Permission{update}})
	super := role.UnmarshalFromDB(role.Snapshot{Name: "Root", HierarchyLevel: 20, IsActive: true, IsSuperAdmin: true})

	got := query.RankHolders([]query.HolderCandidate{
		{ID: "through-a-role", Roles: []*role.Role{approver}},
		{ID: "revoked", Roles: []*role.Role{approver}, Revoked: []*permission.Permission{update}},
		{ID: "super-keeps-it", Roles: []*role.Role{super}, Revoked: []*permission.Permission{update}},
		{ID: "only-a-switched-off-role", Roles: []*role.Role{switchedOff}},
		{ID: "granted", Roles: []*role.Role{plain, switchedOff}, Granted: []membership.GrantedOverride{{Permission: update, ExpiresAt: now.Add(time.Hour)}}},
		{ID: "grant-expired", Granted: []membership.GrantedOverride{{Permission: update, ExpiresAt: now}}},
	}, []string{update.Name()}, now)

	want := []query.RankedHolder{
		{ID: memberid.ID("through-a-role"), Rank: 30},
		{ID: memberid.ID("super-keeps-it"), Rank: 20},
		{ID: memberid.ID("granted"), Rank: 50},
	}
	if !slices.Equal(got, want) {
		t.Errorf("RankHolders = %v, want %v", got, want)
	}
}
