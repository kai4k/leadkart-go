//go:build integration

package hosttest

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func (f HTTPFixture) CreateRoleVia(t *testing.T, token string, body any) (HttpResp, string) {
	t.Helper()
	r := f.RoleWrite(t, http.MethodPost, "/api/v1/roles", token, body)
	var out ports.RoleDto
	if r.Status == http.StatusCreated {
		if err := json.Unmarshal(r.Body, &out); err != nil {
			t.Fatalf("decode create role: %v", err)
		}
	}
	return r, out.ID
}

func (f HTTPFixture) RoleDto(t *testing.T, token, id string) ports.RoleDto {
	t.Helper()
	r := f.AuthedJSON(t, http.MethodGet, "/api/v1/roles/"+id, token, nil)
	var dto ports.RoleDto
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &dto) != nil {
		t.Fatalf("get role %s: %d %s", id, r.Status, r.Body)
	}
	return dto
}

// grantOverrides gives a member route permissions by override (the owner may).
func (f HTTPFixture) GrantOverrides(t *testing.T, ownerTok, membershipID string, granted, revoked []string) {
	t.Helper()
	if revoked == nil {
		revoked = []string{}
	}
	if r := f.AuthedJSON(t, http.MethodPatch, "/api/v1/users/"+membershipID+"/permission-overrides", ownerTok,
		ports.ReplaceUserPermissionOverridesRequest{Granted: granted, Revoked: revoked}); r.Status != http.StatusOK {
		t.Fatalf("overrides for %s: %d %s", membershipID, r.Status, r.Body)
	}
}
