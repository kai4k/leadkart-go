//go:build integration

package hosttest

import (
	"net/http"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

type prHTTP struct {
	F      HTTPFixture
	Owner  RegisteredTenant
	Tl     CreatedMember // Team Lead T
	TlTok  string
	Mgr    CreatedMember // Sales Manager who is nobody's manager here
	MgrTok string
	admin  CreatedMember // Administrator who lost tenant.admin
	AdTok  string
	Peer   CreatedMember // another Team Lead
	PeerTk string
	n      int
}

// exec creates a Sales Executive reporting to T and returns it with a token.
func (w *prHTTP) Exec(t *testing.T) (CreatedMember, string) {
	t.Helper()
	w.n++
	e := w.F.CreateMember(t, w.Owner, "exec")
	w.F.AssignRole(t, w.Owner.AccessToken, e.MembershipID, w.F.RoleIDByName(t, w.Owner.AccessToken, role.SystemRoles.Tenant.SalesExecutive))
	if r := w.F.AuthedJSON(t, http.MethodPut, "/api/v1/users/"+e.MembershipID+"/manager", w.Owner.AccessToken,
		ports.AssignUserManagerRequest{ManagerID: w.Tl.MembershipID}); r.Status != http.StatusOK {
		t.Fatalf("set manager: %d %s", r.Status, r.Body)
	}
	return e, w.F.LoginToken(t, e.Email, e.Password)
}

func (w *prHTTP) Decide(t *testing.T, verb, token, reqID string) HttpResp {
	t.Helper()
	body := any(ports.ApprovePermissionRequestRequest{DecisionReason: "ok"})
	if verb == "deny" {
		body = ports.DenyPermissionRequestRequest{DecisionReason: "not now"}
	}
	return w.F.AuthedJSON(t, http.MethodPost, "/api/v1/permission-requests/"+reqID+"/"+verb, token, body)
}

func NewPRHTTP(t *testing.T) *prHTTP {
	t.Helper()
	f := NewHTTPFixtureAt(t, time.Now)
	owner := f.RegisterAndLogin(t, "prauth")
	w := &prHTTP{F: f, Owner: owner}
	role := func(name string) string { return f.RoleIDByName(t, owner.AccessToken, name) }
	mk := func(prefix, roleName string) CreatedMember {
		m := f.CreateMember(t, owner, prefix)
		f.AssignRole(t, owner.AccessToken, m.MembershipID, role(roleName))
		return m
	}
	w.Tl = mk("tl", RolesTenant.TeamLead)
	w.Peer = mk("peer", RolesTenant.TeamLead)
	w.Mgr = mk("mgr", RolesTenant.SalesManager)
	w.admin = mk("admin", RolesTenant.Administrator)
	f.GrantOverrides(t, owner.AccessToken, w.admin.MembershipID, []string{}, []string{permission.IdentityPermissions.Meta.TenantAdmin})
	w.TlTok = f.LoginToken(t, w.Tl.Email, w.Tl.Password)
	w.PeerTk = f.LoginToken(t, w.Peer.Email, w.Peer.Password)
	w.MgrTok = f.LoginToken(t, w.Mgr.Email, w.Mgr.Password)
	w.AdTok = f.LoginToken(t, w.admin.Email, w.admin.Password)
	return w
}

var RolesTenant = role.SystemRoles.Tenant
