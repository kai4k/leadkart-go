//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// The permission-elevation workflow must never be a path to authority a
// requester could not be given by role: tenant.admin and platform-reserved
// names are not requestable, and a platform-tenant member with no platform
// permission is not an approver. These tests walk the tenant-takeover chain
// through the real mux.

package ports_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// TestHTTP_PermissionRequest_ManagerSelfAppointmentChainIsClosed walks the
// tenant-takeover chain: an HR Manager appoints themselves manager of a
// colluding executive (allowed: they outrank them), the colluder requests tenant.admin, the HR Manager
// approves, and the colluder assigns Company Owner to the HR Manager. Every
// link that still works is reported; the chain must die at the request.
func TestHTTP_PermissionRequest_ManagerSelfAppointmentChainIsClosed(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "chain")
	hr := f.CreateMember(t, owner, "hr")
	colluder := f.CreateMember(t, owner, "exec")
	f.AssignRole(t, owner.AccessToken, hr.MembershipID, f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.HrManager))
	f.AssignRole(t, owner.AccessToken, colluder.MembershipID, f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	hrTok := f.LoginToken(t, hr.Email, hr.Password)

	// Link 1: the HR Manager makes themselves the manager of a member they
	// outrank. That is ordinary team organisation and is allowed (the HR Manager
	// holds identity.users.update again, ADR 0069); the chain must die later, at
	// the request. The cases an HR Manager must NOT be able to do are in
	// TestHTTP_HrManager_CannotAppointOverPeersOrTakeReportsFromEquals.
	if r := f.AuthedJSON(t, http.MethodPut, "/api/v1/users/"+colluder.MembershipID+"/manager", hrTok,
		ports.AssignUserManagerRequest{ManagerID: hr.MembershipID}); r.Status != http.StatusOK {
		t.Fatalf("link 1: HR Manager sets themselves manager of an executive: %d %s, want 200", r.Status, r.Body)
	}

	// Link 2: the colluder asks for tenant.admin.
	colluderTok := f.LoginToken(t, colluder.Email, colluder.Password)
	sub, reqID := f.RequestElevation(t, colluderTok, permission.IdentityPermissions.Meta.TenantAdmin)
	if sub.Status != http.StatusUnprocessableEntity || hosttest.DecodeError(t, sub.Body).Error != "permission_not_requestable" {
		t.Errorf("link 2: tenant.admin request: %d %s, want 422 permission_not_requestable", sub.Status, sub.Body)
	}
	if sub.Status != http.StatusCreated {
		return
	}

	// Links 3 and 4 only run when link 2 let the request in.
	ap := f.ApproveRequest(t, hrTok, reqID)
	t.Logf("link 3: HR Manager approves tenant.admin for the colluder: %d", ap.Status)
	if ap.Status != http.StatusOK {
		return
	}
	colluderTok = f.LoginToken(t, colluder.Email, colluder.Password)
	ownerRole := f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.CompanyOwner)
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+hr.MembershipID+"/roles", colluderTok,
		ports.AssignUserRoleRequest{RoleID: ownerRole}); r.Status == http.StatusOK {
		t.Errorf("TAKEOVER COMPLETE: the HR Manager now holds Company Owner (links 2, 3 and 4 all succeeded)")
	}
}

// TestHTTP_PermissionRequest_StoredNonRequestableRequestCannotBeApproved: a
// pending row written before the rule existed (tenant.admin) is refused on
// approve with 422 permission_not_requestable and stays pending.
func TestHTTP_PermissionRequest_StoredNonRequestableRequestCannotBeApproved(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "stored")
	mgr := f.CreateMember(t, owner, "mgr")
	req := f.CreateMember(t, owner, "req")
	f.AssignRole(t, owner.AccessToken, mgr.MembershipID, f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesManager))
	f.AssignRole(t, owner.AccessToken, req.MembershipID, f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	if r := f.AuthedJSON(t, http.MethodPut, "/api/v1/users/"+req.MembershipID+"/manager", owner.AccessToken,
		ports.AssignUserManagerRequest{ManagerID: mgr.MembershipID}); r.Status != http.StatusOK {
		t.Fatalf("set manager: %d %s", r.Status, r.Body)
	}
	mgrTok := f.LoginToken(t, mgr.Email, mgr.Password)
	reqTok := f.LoginToken(t, req.Email, req.Password)

	_, reqID := f.RequestElevation(t, reqTok, permission.IdentityPermissions.Users.View)
	if reqID == "" {
		t.Fatal("seed request not created")
	}
	// Age the stored row into the old shape: the name becomes tenant.admin.
	identitytest.SetPermissionRequestPermission(t, f.Pool, reqID, permission.IdentityPermissions.Meta.TenantAdmin)

	ap := f.ApproveRequest(t, mgrTok, reqID)
	if ap.Status != http.StatusUnprocessableEntity || hosttest.DecodeError(t, ap.Body).Error != "permission_not_requestable" {
		t.Fatalf("approve stored tenant.admin request: %d %s, want 422 permission_not_requestable", ap.Status, ap.Body)
	}
	got := f.AuthedJSON(t, http.MethodGet, "/api/v1/permission-requests/"+reqID, reqTok, nil)
	var dto ports.PermissionRequestDto
	if err := json.Unmarshal(got.Body, &dto); err != nil || dto.State != "pending" {
		t.Errorf("request after refused approve: %d %s (err %v), want state pending", got.Status, got.Body, err)
	}
	// The approver can still close it by denying it.
	if d := f.AuthedJSON(t, http.MethodPost, "/api/v1/permission-requests/"+reqID+"/deny", mgrTok,
		ports.DenyPermissionRequestRequest{DecisionReason: "not requestable"}); d.Status != http.StatusOK {
		t.Errorf("deny stored request: %d %s", d.Status, d.Body)
	}
}

// TestHTTP_PermissionRequest_OrdinaryPermissionStillFlows: a requestable
// permission goes request → manager approves → the requester holds it.
func TestHTTP_PermissionRequest_OrdinaryPermissionStillFlows(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "flow")
	mgr := f.CreateMember(t, owner, "mgr")
	req := f.CreateMember(t, owner, "req")
	f.AssignRole(t, owner.AccessToken, mgr.MembershipID, f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesManager))
	f.AssignRole(t, owner.AccessToken, req.MembershipID, f.RoleIDByName(t, owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	if r := f.AuthedJSON(t, http.MethodPut, "/api/v1/users/"+req.MembershipID+"/manager", owner.AccessToken,
		ports.AssignUserManagerRequest{ManagerID: mgr.MembershipID}); r.Status != http.StatusOK {
		t.Fatalf("set manager: %d %s", r.Status, r.Body)
	}
	mgrTok := f.LoginToken(t, mgr.Email, mgr.Password)
	reqTok := f.LoginToken(t, req.Email, req.Password)

	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/users", reqTok, nil); r.Status != http.StatusForbidden {
		t.Fatalf("requester lists users before the grant: %d, want 403", r.Status)
	}
	sub, reqID := f.RequestElevation(t, reqTok, permission.IdentityPermissions.Users.View)
	if sub.Status != http.StatusCreated {
		t.Fatalf("submit: %d %s", sub.Status, sub.Body)
	}
	if ap := f.ApproveRequest(t, mgrTok, reqID); ap.Status != http.StatusOK {
		t.Fatalf("approve: %d %s", ap.Status, ap.Body)
	}
	// The approval rotated the requester's stamp (their old token is stale by design); log in again.
	f.EvictStamp(t, req.PersonID)
	reqTok = f.LoginToken(t, req.Email, req.Password)
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/users", reqTok, nil); r.Status != http.StatusOK {
		t.Errorf("requester lists users after the grant: %d %s, want 200", r.Status, r.Body)
	}
}

// TestHTTP_PermissionRequest_PlatformTenantMembersCannotSelfElevate: two
// platform-tenant members with no role must not be able to mint platform
// authority between them. Platform-tenant slug membership is not approver
// authority, and neither is platform.tenants.view: in the platform tenant an
// operator follows rank like anyone else (the operator exemption is
// cross-tenant only, ADR 0069 R3), so a read-only operator cannot approve.
func TestHTTP_PermissionRequest_PlatformTenantMembersCannotSelfElevate(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	plat := f.RegisterPlatformTenant(t)
	a := f.CreateMember(t, plat, "plat-a")
	b := f.CreateMember(t, plat, "plat-b")
	mint := func(m hosttest.CreatedMember, perms ...string) string {
		session, stamp := identitytest.Session(t, f.Pool, m.PersonID, tenancy.ID(plat.TenantID))
		tok, err := f.Issuer.Issue(jwt.IssueArgs{
			PersonID: m.PersonID, TenantID: plat.TenantID, TenantSlug: tenancy.PlatformSlug,
			MembershipID: m.MembershipID, SecurityStamp: stamp,
			IsPlatform: true, Permissions: perms, FamilyID: session,
		})
		if err != nil {
			t.Fatalf("mint: %v", err)
		}
		return tok
	}
	elev := permission.IdentityPermissions.Meta.RequestPermissionElevation
	aTok := mint(a, elev)
	bTok := mint(b)

	sub, _ := f.RequestElevation(t, aTok, permission.IdentityPermissions.Platform.ImpersonationManage)
	if sub.Status != http.StatusUnprocessableEntity || hosttest.DecodeError(t, sub.Body).Error != "permission_not_requestable" {
		t.Errorf("submit platform.impersonation.manage: %d %s, want 422 permission_not_requestable", sub.Status, sub.Body)
	}

	// A requestable permission, approved by a platform member who holds no
	// platform permission at all and is not the manager: refused.
	sub, reqID := f.RequestElevation(t, aTok, permission.IdentityPermissions.Users.View)
	if sub.Status != http.StatusCreated {
		t.Fatalf("submit users.view: %d %s", sub.Status, sub.Body)
	}
	if ap := f.ApproveRequest(t, bTok, reqID); ap.Status != http.StatusNotFound {
		t.Errorf("zero-permission platform member approves: %d %s, want 404", ap.Status, ap.Body)
	}
	if d := f.AuthedJSON(t, http.MethodPost, "/api/v1/permission-requests/"+reqID+"/deny", bTok,
		ports.DenyPermissionRequestRequest{DecisionReason: "not mine to decide"}); d.Status != http.StatusNotFound {
		t.Errorf("zero-permission platform member denies: %d %s, want 404", d.Status, d.Body)
	}

	// A read-only operator (platform.tenants.view) in the platform tenant is
	// refused too: it used to approve (204); it now follows rank.
	opTok := mint(b, permission.IdentityPermissions.Platform.TenantsView)
	if ap := f.ApproveRequest(t, opTok, reqID); ap.Status != http.StatusNotFound || hosttest.DecodeError(t, ap.Body).Error != "permission_request_not_found" {
		t.Errorf("read-only operator approves in the platform tenant: %d %s, want 404 permission_request_not_found", ap.Status, ap.Body)
	}
}

// TestHTTP_HrManager_CannotAppointOverPeersOrTakeReportsFromEquals: with
// identity.users.update back in the HR Manager seed, the manager commands are
// what keep the permission safe. An HR Manager cannot appoint themselves
// manager of someone they do not outrank (a peer manager, an Administrator),
// nor take a report from a manager of equal or higher rank, nor clear such a link.
func TestHTTP_HrManager_CannotAppointOverPeersOrTakeReportsFromEquals(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "hrrank")
	roleID := func(name string) string { return f.RoleIDByName(t, owner.AccessToken, name) }
	hr := f.CreateMember(t, owner, "hr")
	f.AssignRole(t, owner.AccessToken, hr.MembershipID, roleID(role.SystemRoles.Tenant.HrManager))
	peer := f.CreateMember(t, owner, "peer")
	f.AssignRole(t, owner.AccessToken, peer.MembershipID, roleID(role.SystemRoles.Tenant.SalesManager))
	adminM := f.CreateMember(t, owner, "admin")
	f.AssignRole(t, owner.AccessToken, adminM.MembershipID, roleID(role.SystemRoles.Tenant.Administrator))
	senior := f.CreateMember(t, owner, "senior")
	f.AssignRole(t, owner.AccessToken, senior.MembershipID, roleID(role.SystemRoles.Tenant.SeniorManager))
	exec := f.CreateMember(t, owner, "exec")
	f.AssignRole(t, owner.AccessToken, exec.MembershipID, roleID(role.SystemRoles.Tenant.SalesExecutive))
	hrTok := f.LoginToken(t, hr.Email, hr.Password)
	put := func(sub, mgr string) hosttest.HttpResp {
		return f.AuthedJSON(t, http.MethodPut, "/api/v1/users/"+sub+"/manager", hrTok, ports.AssignUserManagerRequest{ManagerID: mgr})
	}
	for name, sub := range map[string]string{"a peer manager": peer.MembershipID, "an Administrator": adminM.MembershipID, "a Senior Manager": senior.MembershipID} {
		r := put(sub, hr.MembershipID)
		if r.Status != http.StatusForbidden || hosttest.DecodeError(t, r.Body).Error != "insufficient_rank" {
			t.Errorf("HR Manager appoints themselves manager of %s: %d %s, want 403 insufficient_rank", name, r.Status, r.Body)
		}
	}
	// an executive reporting to an equal-rank (peer) and to a more senior manager
	execPeer := f.CreateMember(t, owner, "exec-peer")
	f.AssignRole(t, owner.AccessToken, execPeer.MembershipID, roleID(role.SystemRoles.Tenant.SalesExecutive))
	for sub, mgr := range map[string]string{exec.MembershipID: peer.MembershipID, execPeer.MembershipID: senior.MembershipID} {
		if r := f.AuthedJSON(t, http.MethodPut, "/api/v1/users/"+sub+"/manager", owner.AccessToken, ports.AssignUserManagerRequest{ManagerID: mgr}); r.Status != http.StatusOK {
			t.Fatalf("owner links %s: %d %s", sub, r.Status, r.Body)
		}
		if r := put(sub, hr.MembershipID); r.Status != http.StatusForbidden || hosttest.DecodeError(t, r.Body).Error != "insufficient_rank" {
			t.Errorf("HR Manager takes a report from an equal or senior manager: %d %s, want 403 insufficient_rank", r.Status, r.Body)
		}
		if r := f.AuthedJSON(t, http.MethodDelete, "/api/v1/users/"+sub+"/manager", hrTok, nil); r.Status != http.StatusForbidden || hosttest.DecodeError(t, r.Body).Error != "insufficient_rank" {
			t.Errorf("HR Manager clears an equal or senior manager's link: %d %s, want 403 insufficient_rank", r.Status, r.Body)
		}
	}
	// the safe case still works: an unmanaged executive can be taken into the HR team
	free := f.CreateMember(t, owner, "exec-free")
	f.AssignRole(t, owner.AccessToken, free.MembershipID, roleID(role.SystemRoles.Tenant.SalesExecutive))
	if r := put(free.MembershipID, hr.MembershipID); r.Status != http.StatusOK {
		t.Errorf("HR Manager takes an unmanaged executive: %d %s, want 200", r.Status, r.Body)
	}
}
