package query_test

import (
	"context"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

type fixedMemberRoles []query.MemberWithRoles

func (f fixedMemberRoles) ListMembersWithRoles(context.Context, tenant.ID, []membership.ID, bool) ([]query.MemberWithRoles, error) {
	return f, nil
}

func roleAt(name string, level int, system bool) *role.Role {
	return role.UnmarshalFromDB(role.Snapshot{
		ID: testRoleID, TenantID: testTenantID, Name: name, IsSystemDefault: system, HierarchyLevel: level, IsActive: true,
	})
}

func TestTargetPeople_RankIsAuthorityRankOf(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		roles []*role.Role
		want  int
	}{
		{"no role is 99", nil, 99},
		{"a level-0 role that is not the owner counts at 50", []*role.Role{roleAt("Founder", 0, false)}, 50},
		{"the Company Owner is 0", []*role.Role{roleAt(role.SystemRoles.Tenant.CompanyOwner, 0, true)}, 0},
		{"the lowest live level wins", []*role.Role{roleAt("Sales", 30, false), roleAt("Lead", 20, false)}, 20},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := query.NewTargetPeopleHandler(fixedMemberRoles{{
				ID: testMembershipID, PersonID: testPersonID, FirstName: "Asha", LastName: "Rao", Status: "active", Roles: tc.roles,
			}})
			got, err := h.Handle(t.Context(), query.TargetPeopleQuery{TenantID: testTenantID, All: true})
			if err != nil || len(got) != 1 {
				t.Fatalf("got %v, %v", got, err)
			}
			if got[0].Rank != tc.want || got[0].Name != "Asha Rao" || !got[0].Active {
				t.Fatalf("got %+v, want rank %d", got[0], tc.want)
			}
		})
	}
}
