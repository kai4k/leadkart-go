//go:build integration

package hosttest

import (
	"context"
	"net/http"
	"sync"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// recoveryWorld is one company with the personas of the matrix.
type recoveryWorld struct {
	f                 HTTPFixture
	Owner             RegisteredTenant
	Admin, Admin2, Hr CreatedMember
	AdminTok, HrTok   string
	Exec, Exec2       CreatedMember
	ExecTok, Exec2Tok string
}

func NewRecoveryWorld(t *testing.T, f HTTPFixture, prefix string) recoveryWorld {
	t.Helper()
	w := recoveryWorld{f: f, Owner: f.RegisterAndLogin(t, prefix)}
	tok := w.Owner.AccessToken
	roleID := func(name string) string { return f.RoleIDByName(t, tok, name) }
	member := func(name, roleID string) CreatedMember {
		m := f.CreateMember(t, w.Owner, name)
		f.AssignRole(t, tok, m.MembershipID, roleID)
		return m
	}
	w.Admin = member("admin", roleID(role.SystemRoles.Tenant.Administrator))
	w.Admin2 = member("admin2", roleID(role.SystemRoles.Tenant.Administrator))
	// A Manager-tier HR role holding identity.users.update: edits profiles, never a sign-in (ACR-C1).
	hrRole := f.CustomRole(t, tok, "People Desk", role.HierarchyLevelManager)
	for _, perm := range []string{permission.IdentityPermissions.Users.View, permission.IdentityPermissions.Users.Update, "notifications.inbox.read"} {
		if r := f.GrantRolePerm(t, tok, hrRole, perm); r.Status != http.StatusOK {
			t.Fatalf("grant %s to the HR role: %d %s", perm, r.Status, r.Body)
		}
	}
	w.Hr = member("hr", hrRole)
	w.Exec = member("exec", roleID(role.SystemRoles.Tenant.SalesExecutive))
	w.Exec2 = member("exec2", roleID(role.SystemRoles.Tenant.SalesExecutive))
	w.AdminTok = f.LoginToken(t, w.Admin.Email, w.Admin.Password)
	w.HrTok = f.LoginToken(t, w.Hr.Email, w.Hr.Password)
	w.ExecTok = f.LoginToken(t, w.Exec.Email, w.Exec.Password)
	w.Exec2Tok = f.LoginToken(t, w.Exec2.Email, w.Exec2.Password)
	return w
}

func FreshAddress(prefix string) string {
	id := ids.NewV7().String()
	return prefix + "-" + id[len(id)-12:] + "@http.test"
}

// askEmailChange creates the caller's request and answers it.
func (f HTTPFixture) AskEmailChange(t *testing.T, tok, newEmail string) ports.EmailChangeRequestDto {
	t.Helper()
	r := f.AuthedJSON(t, http.MethodPost, "/api/v1/email-change-requests", tok,
		ports.CreateEmailChangeRequestRequest{NewEmail: newEmail, Reason: "My work address changed"})
	f.WantStatus(t, "create a request", r, http.StatusCreated)
	return DecodeInto[ports.EmailChangeRequestDto](t, r.Body)
}

// storedRequest reads a request's state and cancel cause from the table, so a test reads a
// row no route would show it.
func (f HTTPFixture) StoredRequest(t *testing.T, id string) (state, cancelCause string) {
	t.Helper()
	r := identitytest.EmailChangeRequestByID(t.Context(), t, f.Pool, id)
	if r.CancelCause != nil {
		cancelCause = *r.CancelCause
	}
	return r.State, cancelCause
}

// staffTokenOf mints a platform-operator token for a company's owner (the stamp of their login
// there and their session in it), so a test can make a company member act as LeadKart staff too.
func (f HTTPFixture) StaffTokenOf(t *testing.T, r RegisteredTenant) string {
	t.Helper()
	p := permission.IdentityPermissions
	session, stamp := identitytest.Session(t, f.Pool, r.PersonID, tenancy.ID(r.TenantID))
	tok, err := f.Issuer.Issue(jwt.IssueArgs{
		PersonID: r.PersonID, TenantID: r.TenantID, TenantSlug: "platform", MembershipID: r.MembershipID,
		SecurityStamp: stamp, FamilyID: session,
		IsPlatform: true, Permissions: []string{p.Platform.TenantsView, p.Platform.UsersView, p.Platform.UsersManage},
	})
	if err != nil {
		t.Fatalf("mint staff token: %v", err)
	}
	return tok
}

// raceTwo fires both requests at the same instant and answers both responses.
func (f HTTPFixture) RaceTwo(t *testing.T, a, b func(ctx context.Context) (HttpResp, error)) (HttpResp, HttpResp) {
	t.Helper()
	var ra, rb HttpResp
	var ea, eb error
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); <-start; ra, ea = a(t.Context()) }()
	go func() { defer wg.Done(); <-start; rb, eb = b(t.Context()) }()
	close(start)
	wg.Wait()
	if ea != nil || eb != nil {
		t.Fatalf("race: %v / %v", ea, eb)
	}
	return ra, rb
}

// wantSwitchedOff asserts the 403 membership_switched_off of a right password of a person
// switched off and Active nowhere (review M7).
func (f HTTPFixture) WantSwitchedOff(t *testing.T, what, addr, password string) {
	t.Helper()
	f.WantForbidden(t, what, f.PostJSON(t, "/api/v1/auth/login", ports.LoginRequest{Email: addr, Password: password, DeviceLabel: "http"}),
		http.StatusForbidden, ports.ErrCodeMembershipSwitchedOff)
}

// wantSignInRefused asserts the generic 401 for a sign-in with password.
func (f HTTPFixture) WantSignInRefused(t *testing.T, what, addr, password string) {
	t.Helper()
	f.WantForbidden(t, what, f.PostJSON(t, "/api/v1/auth/login", ports.LoginRequest{Email: addr, Password: password, DeviceLabel: "http"}),
		http.StatusUnauthorized, ports.ErrCodeInvalidCredentials)
}

// wantMustChange asserts that password signs in and must be changed.
func (f HTTPFixture) WantMustChange(t *testing.T, what, addr, password string) {
	t.Helper()
	if !f.RawLogin(t, addr, password).MustChangePassword {
		t.Fatalf("%s signs in without must_change_password", what)
	}
}
