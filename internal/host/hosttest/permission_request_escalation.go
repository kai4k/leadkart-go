//go:build integration

package hosttest

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/slug"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

const ElevationReason = "needed for the quarterly close"

func (f HTTPFixture) AssignRole(t *testing.T, token, membershipID, roleID string) {
	t.Helper()
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+membershipID+"/roles", token,
		ports.AssignUserRoleRequest{RoleID: roleID}); r.Status != http.StatusOK {
		t.Fatalf("assign role %s to %s: %d %s", roleID, membershipID, r.Status, r.Body)
	}
}

func (f HTTPFixture) RequestElevation(t *testing.T, token, perm string) (HttpResp, string) {
	t.Helper()
	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/permission-requests", token,
		ports.CreatePermissionRequestRequest{Permission: perm, Reason: ElevationReason})
	var out ports.CreatePermissionRequestResponse
	if r.Status == http.StatusCreated {
		if err := json.Unmarshal(r.Body, &out); err != nil {
			t.Fatalf("decode request: %v", err)
		}
	}
	return r, out.RequestID
}

func (f HTTPFixture) ApproveRequest(t *testing.T, token, requestID string) HttpResp {
	t.Helper()
	return f.AuthedJSON(t, http.MethodPost, "/api/v1/permission-requests/"+requestID+"/approve", token,
		ports.ApprovePermissionRequestRequest{DecisionReason: "ok"})
}

// registerPlatformTenant onboards the tenant whose slug is "platform", so its
// members' tokens are slug-anchored platform principals.
func (f HTTPFixture) RegisterPlatformTenant(t *testing.T) RegisteredTenant {
	t.Helper()
	slugVO, err := slug.New(tenancy.PlatformSlug)
	if err != nil {
		t.Fatalf("slug: %v", err)
	}
	addr, err := email.New("platform-owner@http.test")
	if err != nil {
		t.Fatalf("email: %v", err)
	}
	const password = "Correct-Horse-Battery-9!platform"
	out, err := f.App.Commands.RegisterTenant.Handle(t.Context(), command.RegisterTenantCommand{
		Slug: slugVO, LegalName: "Platform Pvt Ltd", DisplayName: "Platform",
		AdminEmail: addr, AdminPassword: password, AdminFirstName: "Platform", AdminLastName: "Owner",
	})
	if err != nil {
		t.Fatalf("register platform tenant: %v", err)
	}
	return RegisteredTenant{
		TenantID: string(out.TenantID), PersonID: string(out.PersonID), MembershipID: string(out.MembershipID),
		Slug: tenancy.PlatformSlug, AccessToken: f.LoginToken(t, addr.String(), password),
	}
}
