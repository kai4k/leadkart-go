//go:build integration

package hosttest

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// addSecondOwner makes a new member of v's tenant a Company Owner and returns it.
func (f HTTPFixture) AddSecondOwner(t *testing.T, v RegisteredTenant, prefix string) CreatedMember {
	t.Helper()
	m := f.CreateMember(t, v, prefix)
	f.AssignRole(t, v.AccessToken, m.MembershipID, f.RoleIDByName(t, v.AccessToken, role.SystemRoles.Tenant.CompanyOwner))
	return m
}

// activeOwners counts the tenant's active Company Owners as the owner (a
// third observer that is never part of a race) sees them.
func (f HTTPFixture) ActiveOwners(t *testing.T, observer, ownerRole string) int {
	t.Helper()
	r := f.AuthedJSON(t, http.MethodGet, "/api/v1/users?page_size=200", observer, nil)
	if r.Status != http.StatusOK {
		t.Fatalf("list users: %d %s", r.Status, r.Body)
	}
	var out ports.ListUsersResponse
	if err := json.Unmarshal(r.Body, &out); err != nil {
		t.Fatalf("decode users: %v", err)
	}
	n := 0
	for _, u := range out.Users {
		if u.Status == "active" && slices.Contains(u.RoleIDs, ownerRole) {
			n++
		}
	}
	return n
}
