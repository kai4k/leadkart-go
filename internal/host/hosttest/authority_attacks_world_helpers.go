//go:build integration

package hosttest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// atkPersona is one member of the attack world.
type atkPersona struct {
	CreatedMember
	key  string
	rank int
	tok  string
}

// atkSpec describes a persona the world builds.
type atkSpec struct {
	key      string
	roleName string
	rank     int
	routes   bool // holds the identity route permissions by override
}

const (
	CustomRoleName = "Custom Level 40"
	ShellRoleName  = "Shell Role" // level 60, no holders: the safe target of every role edit
)

// atkRoutePerms are the identity route permissions every non-owner, non-admin persona is
// given by override, so the route gate never answers before the policy does. The three
// role-management names are NOT among them: they are LeadKart platform authority (ADR 0073
// addendum), so a company persona cannot hold them and a role write by a persona is the gate's 403.
// identity.users.create is NOT among them: the owner ruling of 2026-11-21 makes it
// admin-tier-only, so the override route refuses it below the tier. The world plants
// it as STALE DATA instead (plantStaleAddUsers), as an existing tenant holds it.
func AtkRoutePerms() []string {
	p := permission.IdentityPermissions
	return []string{
		p.Users.View, p.Users.Update, p.Users.Deactivate, p.Users.Reactivate, p.Users.UpdatePermissions,
		p.Roles.View, p.Roles.Assign, p.Roles.Revoke, p.Roles.Approve,
	}
}

func atkSpecs() []atkSpec {
	r := role.SystemRoles.Tenant
	return []atkSpec{
		{"owner2", r.CompanyOwner, 0, false},
		{"admin", r.Administrator, 10, false},
		{"office", r.OfficeAdministrator, 10, false},
		{"adminRO", r.Administrator, 10, false}, // loses tenant.admin, keeps the read bundle (an existing tenant's Administrator)
		{"senior", r.SeniorManager, 15, true},
		{"sales", r.SalesManager, 20, true},
		{"hr", r.HrManager, 20, true},
		{"lead", r.TeamLead, 30, true},
		{"exec", r.SalesExecutive, 50, true},
		{"exec2", r.SalesExecutive, 50, true}, // the colluder
		{"custom", CustomRoleName, 40, true},
		{"norole", "", 99, true},
	}
}

// attackWorld is the shared fixture of the attack suite.
type AttackWorld struct {
	F      HTTPFixture
	Owner  RegisteredTenant
	Victim RegisteredTenant
	VExec  CreatedMember // a member of the victim tenant
	Roles  map[string]string
	Who    map[string]*atkPersona
	Gone   CreatedMember // a deactivated Sales Executive
	// goneOwner is a deactivated Company Owner (the target of reactivation attacks).
	GoneOwner CreatedMember
	// watched are permission-request ids whose state the snapshot records.
	watched []string
}

// newAttackWorld builds the tenant, the personas, the reporting lines and the
// tokens. Every change is made BEFORE any persona logs in, so no token is stale.
func NewAttackWorld(t *testing.T) *AttackWorld {
	t.Helper()
	return NewAttackWorldWith(t, false)
}

// newAttackWorldWith is [newAttackWorld] on the production stack when cascade is
// set: stamp rotations evict the stamp cache and deactivations revoke refresh
// families, so a stale token answers 401 on the next request.
func NewAttackWorldWith(t *testing.T, cascade bool) *AttackWorld {
	t.Helper()
	f := newHTTPFixtureWith(t, time.Now, cascade)
	w := &AttackWorld{F: f, Owner: f.RegisterAndLogin(t, "atk"), Victim: f.RegisterAndLogin(t, "atkvic"),
		Roles: map[string]string{}, Who: map[string]*atkPersona{}}
	ownTok := w.Owner.AccessToken
	rr := role.SystemRoles.Tenant
	for _, n := range []string{rr.CompanyOwner, rr.Administrator, rr.OfficeAdministrator, rr.SeniorManager, rr.SalesManager, rr.HrManager, rr.TeamLead, rr.SalesExecutive} {
		w.Roles[n] = f.RoleIDByName(t, ownTok, n)
	}
	w.Roles[CustomRoleName] = f.CustomRole(t, ownTok, CustomRoleName, 40)
	if r := f.GrantRolePerm(t, ownTok, w.Roles[CustomRoleName], permission.IdentityPermissions.Tasks.WorkItems.Read); r.Status != http.StatusOK {
		t.Fatalf("custom role permission: %d %s", r.Status, r.Body)
	}

	w.Roles[ShellRoleName] = f.CustomRole(t, ownTok, ShellRoleName, 60)

	for _, s := range atkSpecs() {
		m := f.CreateMember(t, w.Owner, s.key)
		p := &atkPersona{CreatedMember: m, key: s.key, rank: s.rank}
		w.Who[s.key] = p
		if s.roleName != "" {
			f.AssignRole(t, ownTok, m.MembershipID, w.Roles[s.roleName])
		}
		if s.routes {
			f.GrantOverrides(t, ownTok, m.MembershipID, AtkRoutePerms(), nil)
		}
	}
	pm := permission.IdentityPermissions
	f.GrantOverrides(t, ownTok, w.Who["adminRO"].MembershipID,
		[]string{pm.Users.View, pm.Roles.View, pm.Tenants.View, pm.Meta.RequestPermissionElevation}, []string{pm.Meta.TenantAdmin})

	// reporting lines: exec -> lead -> sales -> senior -> admin ; exec2 -> lead ; hr -> senior
	for sub, mgr := range map[string]string{"exec": "lead", "exec2": "lead", "lead": "sales", "sales": "senior", "hr": "senior", "senior": "admin"} {
		f.SetManager(t, ownTok, w.Who[sub].MembershipID, w.Who[mgr].MembershipID)
	}
	// a deactivated member to attack reactivation with
	w.Gone = f.CreateMember(t, w.Owner, "gone")
	f.AssignRole(t, ownTok, w.Gone.MembershipID, w.Roles[rr.SalesExecutive])
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+w.Gone.MembershipID+"/departures", ownTok, ports.MarkUserLeftRequest{Reason: "world setup"}); r.Status != http.StatusOK {
		t.Fatalf("deactivate gone: %d %s", r.Status, r.Body)
	}
	w.GoneOwner = f.CreateMember(t, w.Owner, "goneowner")
	f.AssignRole(t, ownTok, w.GoneOwner.MembershipID, w.Roles[rr.CompanyOwner])
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+w.GoneOwner.MembershipID+"/departures", ownTok, ports.MarkUserLeftRequest{Reason: "world setup"}); r.Status != http.StatusOK {
		t.Fatalf("deactivate goneOwner: %d %s", r.Status, r.Body)
	}
	w.VExec = f.CreateMember(t, w.Victim, "vexec")
	f.AssignRole(t, w.Victim.AccessToken, w.VExec.MembershipID, f.RoleIDByName(t, w.Victim.AccessToken, rr.SalesExecutive))

	w.plantStaleAddUsers(t)

	for _, p := range w.Who {
		p.tok = f.LoginToken(t, p.Email, p.Password)
	}
	return w
}

// tok resolves a persona key to its access token ("owner" is the registered owner).
func (w *AttackWorld) Tok(t *testing.T, key string) string {
	t.Helper()
	switch key {
	case "owner":
		return w.Owner.AccessToken
	case "":
		return ""
	}
	p, ok := w.Who[key]
	if !ok {
		t.Fatalf("unknown persona %q", key)
	}
	return p.tok
}

// mid resolves a persona key to its membership id.
func (w *AttackWorld) Mid(t *testing.T, key string) string {
	t.Helper()
	if key == "owner" {
		return w.Owner.MembershipID
	}
	p, ok := w.Who[key]
	if !ok {
		t.Fatalf("unknown persona %q", key)
	}
	return p.MembershipID
}

// rank is the rank of a persona the world was built with.
func (w *AttackWorld) Rank(key string) int {
	if key == "owner" {
		return 0
	}
	return w.Who[key].rank
}

// overridesOf reads a member's stored override lists through the repository.
func (w *AttackWorld) OverridesOf(t *testing.T, tenantID, membershipID string) string {
	t.Helper()
	m, err := adapters.NewMembershipRepository(w.F.Pool, pg.NewTransactor(w.F.Pool)).GetByID(t.Context(), tenancy.ID(tenantID), memberid.ID(membershipID))
	if err != nil {
		t.Fatalf("read membership %s: %v", membershipID, err)
	}
	var granted, revoked []string
	for _, g := range m.GrantedPermissions() {
		granted = append(granted, g.Permission.Name()+"@"+g.ExpiresAt.UTC().Format(time.RFC3339))
	}
	for _, r := range m.RevokedPermissions() {
		revoked = append(revoked, r.Name())
	}
	slices.Sort(granted)
	slices.Sort(revoked)
	return fmt.Sprintf("granted=%v revoked=%v", granted, revoked)
}

// snapshot renders every fact an attack could move, in both tenants, as one string.
func (w *AttackWorld) Snapshot(t *testing.T) string {
	t.Helper()
	return w.SnapshotOf(t, w.Owner) + w.SnapshotOf(t, w.Victim) + w.SnapshotRequests(t)
}

// snapshotOf renders the members, roles, role permissions and overrides of one tenant.
func (w *AttackWorld) SnapshotOf(t *testing.T, reg RegisteredTenant) string {
	t.Helper()
	var b strings.Builder
	for _, ten := range []struct {
		name string
		reg  RegisteredTenant
	}{{reg.Slug, reg}} {
		users := w.ListUsers(t, ten.reg.AccessToken)
		slices.SortFunc(users, func(a, c ports.UserDto) int { return strings.Compare(a.MembershipID, c.MembershipID) })
		for _, u := range users {
			rs := slices.Clone(u.RoleIDs)
			slices.Sort(rs)
			fmt.Fprintf(&b, "%s user %s %s roles=%v mgr=%s %s/%s/%s | %s\n", ten.name, u.MembershipID, u.Status, rs, u.ReportsTo,
				u.Designation, u.Department, u.StatusMessage, w.OverridesOf(t, ten.reg.TenantID, u.MembershipID))
		}
		r := w.F.AuthedJSON(t, http.MethodGet, "/api/v1/roles", ten.reg.AccessToken, nil)
		var lr ports.ListRolesResponse
		if r.Status != http.StatusOK || json.Unmarshal(r.Body, &lr) != nil {
			t.Fatalf("snapshot roles: %d %s", r.Status, r.Body)
		}
		slices.SortFunc(lr.Roles, func(a, c ports.RoleDto) int { return strings.Compare(a.ID, c.ID) })
		for _, rd := range lr.Roles {
			ps := slices.Clone(rd.Permissions)
			slices.Sort(ps)
			fmt.Fprintf(&b, "%s role %s %q lvl=%d parent=%s perms=%v\n", ten.name, rd.ID, rd.Name, rd.HierarchyLevel, rd.ParentRoleID, ps)
		}
	}
	return b.String()
}

// snapshotRequests renders the watched permission requests and the owner's approver queue.
func (w *AttackWorld) SnapshotRequests(t *testing.T) string {
	t.Helper()
	var b strings.Builder
	for _, id := range w.watched {
		r := w.F.AuthedJSON(t, http.MethodGet, "/api/v1/permission-requests/"+id, w.Owner.AccessToken, nil)
		var d ports.PermissionRequestDto
		if r.Status != http.StatusOK || json.Unmarshal(r.Body, &d) != nil {
			t.Fatalf("snapshot request %s: %d %s", id, r.Status, r.Body)
		}
		fmt.Fprintf(&b, "request %s %s by %s %s decider=%s expires=%s\n", d.ID, d.Permission, d.RequesterMembershipID, d.State, d.ApproverMembershipID, d.ExpiresAt.UTC().Format(time.RFC3339))
	}
	q := w.F.AuthedJSON(t, http.MethodGet, "/api/v1/permission-requests?role=approver&page_size=100", w.Owner.AccessToken, nil)
	var ql ports.ListPermissionRequestsResponse
	if q.Status != http.StatusOK || json.Unmarshal(q.Body, &ql) != nil {
		t.Fatalf("snapshot queue: %d %s", q.Status, q.Body)
	}
	for _, d := range ql.Requests {
		fmt.Fprintf(&b, "queued %s %s by %s %s\n", d.ID, d.Permission, d.RequesterMembershipID, d.State)
	}
	return b.String()
}

// listUsers returns every member of a tenant as its owner sees them.
func (w *AttackWorld) ListUsers(t *testing.T, ownerTok string) []ports.UserDto {
	t.Helper()
	r := w.F.AuthedJSON(t, http.MethodGet, "/api/v1/users?page_size=200", ownerTok, nil)
	var out ports.ListUsersResponse
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &out) != nil {
		t.Fatalf("list users: %d %s", r.Status, r.Body)
	}
	return out.Users
}

// attack is one row of an attack table.
type Attack struct {
	Who    string // persona key; "owner" is the registered owner; "" is anonymous
	Tok    string // overrides who when set (a minted token)
	What   string
	Method string
	Path   string
	Body   any
	Hdr    map[string]string
	Status int
	Alt    int    // a second acceptable status (0 = none)
	Code   string // "" skips the code check (the status is still checked)
	// allowChange marks a row that is a control: the request is expected to succeed
	// and the world to change, so the unchanged-state check is skipped.
	allowChange bool
}

// run fires every row and checks status, code and (for a refusal) that nothing moved.
func (w *AttackWorld) AssertRows(t *testing.T, rows []Attack) {
	t.Helper()
	for _, a := range rows {
		name := a.Who + " " + a.What
		// arch-test:serial — rows share one world; each row's snapshot comparison needs the previous row finished.
		t.Run(name, func(t *testing.T) {
			tok := a.Tok
			if tok == "" {
				tok = w.Tok(t, a.Who)
			}
			before := w.Snapshot(t)
			r := w.F.DoWithHeaders(t, a.Method, a.Path, tok, a.Body, a.Hdr)
			if r.Status != a.Status && (a.Alt == 0 || r.Status != a.Alt) {
				t.Errorf("%s %s: %d %s, want %d %s", a.Method, a.Path, r.Status, r.Body, a.Status, a.Code)
			} else if !codeMatches(a.Code, r.Body) {
				t.Errorf("%s %s: %d %s, want code %s", a.Method, a.Path, r.Status, r.Body, a.Code)
			}
			if a.allowChange {
				return
			}
			if after := w.Snapshot(t); after != before {
				t.Errorf("%s %s changed the world although it was refused (%d):\n%s", a.Method, a.Path, r.Status, SnapshotDiff(before, after))
			}
		})
	}
}

// snapshotDiff names the lines that differ between two snapshots.
func SnapshotDiff(before, after string) string {
	bl, al := strings.Split(before, "\n"), strings.Split(after, "\n")
	var out []string
	for _, l := range bl {
		if !slices.Contains(al, l) {
			out = append(out, "- "+l)
		}
	}
	for _, l := range al {
		if !slices.Contains(bl, l) {
			out = append(out, "+ "+l)
		}
	}
	return strings.Join(out, "\n")
}

// assertGrouped is [attackWorld.assertRows] for big matrices: the world is snapshotted once
// per persona (rows are grouped by who) instead of once per row. Status and code
// are still checked per row; a persona whose batch moved the world is reported
// with the diff, and the row labels in the log narrow it down.
func (w *AttackWorld) AssertGrouped(t *testing.T, rows []Attack) {
	t.Helper()
	var order []string
	groups := map[string][]Attack{}
	for _, a := range rows {
		if _, ok := groups[a.Who]; !ok {
			order = append(order, a.Who)
		}
		groups[a.Who] = append(groups[a.Who], a)
	}
	for _, who := range order {
		// arch-test:serial — personas share one world; each group's snapshot comparison needs the previous group finished.
		t.Run(who, func(t *testing.T) {
			before := w.Snapshot(t)
			for _, a := range groups[who] {
				tok := a.Tok
				if tok == "" {
					tok = w.Tok(t, a.Who)
				}
				wantStatus, wantAlt, wantCode, hdr := a.Status, a.Alt, a.Code, a.Hdr
				if companyRoleWrite(a, tok) {
					// Owner ruling 2026-11-25: a role write is LeadKart platform authority, so every company
					// persona is answered by the route gate whatever the rank ladder would have said. The
					// ladder itself is covered by the policy unit tests and the platform-actor scenarios.
					wantStatus, wantAlt, wantCode = http.StatusForbidden, 0, "forbidden"
					hdr = map[string]string{"X-HTTP-As-Company": "1"}
					for k, v := range a.Hdr {
						hdr[k] = v
					}
				}
				r := w.F.DoWithHeaders(t, a.Method, a.Path, tok, a.Body, hdr)
				if testing.Verbose() {
					t.Logf("[%s] %s %s -> %d %s", a.What, a.Method, a.Path, r.Status, ErrCodeOf(r))
				}
				if r.Status != wantStatus && (wantAlt == 0 || r.Status != wantAlt) {
					t.Errorf("[%s] %s %s: %d %s, want %d %s", a.What, a.Method, a.Path, r.Status, r.Body, wantStatus, wantCode)
				} else if !codeMatches(wantCode, r.Body) {
					t.Errorf("[%s] %s %s: %d %s, want code %s", a.What, a.Method, a.Path, r.Status, r.Body, wantCode)
				}
			}
			if after := w.Snapshot(t); after != before {
				t.Errorf("persona %s's refused requests changed the world: %s", who, SnapshotDiff(before, after))
			}
		})
	}
}

// errCodeOf is the error code of a response body, "" when it carries none.
func ErrCodeOf(r HttpResp) string {
	var er ports.ErrorResponse
	if json.Unmarshal(r.Body, &er) != nil {
		return ""
	}
	return er.Error
}

// codeMatches reports whether the response body carries one of the "|"-separated
// error codes in want; an empty want accepts any code.
func codeMatches(want string, body []byte) bool {
	if want == "" {
		return true
	}
	var er ports.ErrorResponse
	if json.Unmarshal(body, &er) != nil {
		return false
	}
	return slices.Contains(strings.Split(want, "|"), er.Error)
}

// companyRoleWrite: the row is a role write made with a company token (no operator scope header).
func companyRoleWrite(a Attack, token string) bool {
	if !IsPlatformRoleWrite(a.Method, a.Path) || a.Hdr["X-Tenant-Id"] != "" {
		return false
	}
	tenantID, platform, impersonating := tokenFacts(token)
	return tenantID != "" && !platform && !impersonating
}

// impersonationToken opens an impersonation session into the world's tenant and returns its access token:
// a platform actor acting inside the company, Admin-equivalent whatever rank it claims.
func (w *AttackWorld) ImpersonationToken(t *testing.T) string {
	t.Helper()
	p := permission.IdentityPermissions
	opTok := MintOperatorJWTExact(t, w.F, "", []string{p.Platform.ImpersonationManage, p.Platform.TenantsView}, false)
	sess := w.F.AuthedJSON(t, http.MethodPost, "/api/v1/platform/impersonation/sessions", opTok,
		ports.CreateImpersonationSessionRequest{TargetTenantID: w.Owner.TenantID, Reason: "attack suite session", DurationMinutes: 30})
	if sess.Status != http.StatusCreated {
		t.Fatalf("create session: %d %s", sess.Status, sess.Body)
	}
	var out ports.CreateImpersonationSessionResponse
	if err := json.Unmarshal(sess.Body, &out); err != nil {
		t.Fatalf("decode session: %v", err)
	}
	return out.AccessToken
}
