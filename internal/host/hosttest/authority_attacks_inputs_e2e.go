//go:build integration

package hosttest

import (
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// idRoute is an authority route that takes one id in its path.
type idRoute struct {
	What, Method, Tmpl string // tmpl has one %s for the id
	Body               any
}

func MemberIDRoutes(roleID string) []idRoute {
	return []idRoute{
		{"deactivate", http.MethodPost, "/api/v1/users/%s/departures", ports.MarkUserLeftRequest{Reason: "id game"}},
		{"reactivate", http.MethodPost, "/api/v1/users/%s/reactivate", nil},
		{"assign role", http.MethodPost, "/api/v1/users/%s/roles", ports.AssignUserRoleRequest{RoleID: roleID}},
		{"revoke role", http.MethodDelete, "/api/v1/users/%s/roles/" + roleID, nil},
		{"overrides", http.MethodPatch, "/api/v1/users/%s/permission-overrides", ports.ReplaceUserPermissionOverridesRequest{Granted: []string{}, Revoked: []string{}}},
		{"clear manager", http.MethodDelete, "/api/v1/users/%s/manager", nil},
		{"profile", http.MethodPatch, "/api/v1/users/%s/profile", ports.UpdateUserProfileRequest{Designation: "id game"}},
	}
}

func RoleIDRoutes() []idRoute {
	p := permission.IdentityPermissions
	return []idRoute{
		{"rename", http.MethodPatch, "/api/v1/roles/%s", map[string]any{"name": "Id Game"}},
		{"re-level", http.MethodPatch, "/api/v1/roles/%s", map[string]any{"hierarchy_level": 70}},
		{"replace permissions", http.MethodPut, "/api/v1/roles/%s/permissions", ports.ReplaceRolePermissionsRequest{Permissions: []string{}}},
		{"grant", http.MethodPost, "/api/v1/roles/%s/permissions/grant", ports.RolePermissionRequest{Permission: p.Tasks.WorkItems.Read}},
		{"revoke", http.MethodPost, "/api/v1/roles/%s/permissions/revoke", ports.RolePermissionRequest{Permission: p.Tasks.WorkItems.Read}},
		{"parent", http.MethodPatch, "/api/v1/roles/%s/parent", map[string]any{"parent_role_id": nil}},
		{"deactivate", http.MethodPost, "/api/v1/roles/%s/deactivate", nil},
	}
}

// assertIdRows runs rows whose acceptable statuses are a family: status is the
// expected one and alt (400) is also fine, but a 2xx or 5xx never is.
func (w *AttackWorld) AssertIdRows(t *testing.T, rows []Attack) {
	t.Helper()
	before := w.Snapshot(t)
	for _, a := range rows {
		// A role write by a company persona is refused by the route gate (owner ruling 2026-11-25).
		r := w.F.DoWithHeaders(t, a.Method, a.Path, w.Tok(t, a.Who), a.Body, AsCompanyHdr)
		if r.Status < 400 || r.Status >= 500 {
			t.Errorf("[%s] %s %s: %d %s, want a 4xx refusal", a.What, a.Method, a.Path, r.Status, r.Body)
			continue
		}
		if r.Status != a.Status && r.Status != a.Alt && r.Status != http.StatusUnprocessableEntity && r.Status != http.StatusNotFound && r.Status != http.StatusForbidden {
			t.Errorf("[%s] %s %s: %d %s, want %d (or %d)", a.What, a.Method, a.Path, r.Status, r.Body, a.Status, a.Alt)
		}
	}
	if after := w.Snapshot(t); after != before {
		t.Errorf("the id games changed the world: %s", SnapshotDiff(before, after))
	}
}
