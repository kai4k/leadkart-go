//go:build integration

// arch-test:no-timeout-needed — newAttackWorld → newHTTPFixtureWith →
// startWiredPostgresForHTTP uses context.WithTimeout(90s) internally; per-request
// HTTP uses t.Context().

// End-to-end tests for the identity contract gaps the web input audit found
// (branch fix/commerce-integrity, second round). One test per item group.

package ports_test

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/adapters/db"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// C1: the single read returns the overrides to the callers who may change them,
// a save that re-sends what the read returned changes nothing (a time-bound
// grant keeps its expiry and cannot be extended), and nobody else sees them.
func TestHTTP_C1_UserReadReturnsOverridesAndASaveCannotErase(t *testing.T) {
	t.Parallel()
	w := hosttest.NewAttackWorld(t)
	p := permission.IdentityPermissions
	f := w.F
	// a member of its own: the world plants a stale tier-only grant on its personas, which a re-send is rightly refused
	cm := f.CreateMember(t, w.Owner, "c1target")
	exec := cm.MembershipID
	f.AssignRole(t, w.Owner.AccessToken, exec, w.Roles[role.SystemRoles.Tenant.SalesExecutive])
	f.GrantOverrides(t, w.Owner.AccessToken, exec, hosttest.AtkRoutePerms(), nil)
	own := w.Owner.AccessToken

	// a time-bound grant from an approved permission request, and a deliberate revocation
	req, reqID := f.RequestElevation(t, f.LoginToken(t, cm.Email, cm.Password), p.Inventory.Catalog.Manage)
	if req.Status != http.StatusCreated {
		t.Fatalf("submit: %d %s", req.Status, req.Body)
	}
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/permission-requests/"+reqID+"/approve", own, ports.ApprovePermissionRequestRequest{DecisionReason: "c1"}); r.Status != http.StatusOK {
		t.Fatalf("approve: %d %s", r.Status, r.Body)
	}
	ov := w.OverridesFor(t, own, exec)
	if ov == nil {
		t.Fatal("the owner is shown no overrides on the single read")
	}
	var timed *ports.GrantedOverrideDto
	for i := range ov.Granted {
		if ov.Granted[i].Name == p.Inventory.Catalog.Manage {
			timed = &ov.Granted[i]
		}
	}
	if timed == nil || timed.ExpiresAt.IsZero() || !timed.ExpiresAt.After(time.Now()) {
		t.Fatalf("the approved grant is %+v in %+v, want present with a future expires_at", timed, ov.Granted)
	}
	for _, perm := range hosttest.AtkRoutePerms() {
		if !slices.ContainsFunc(ov.Granted, func(g ports.GrantedOverrideDto) bool { return g.Name == perm && g.ExpiresAt.IsZero() }) {
			t.Errorf("the permanent grant %s is missing or time-bound: %+v", perm, ov.Granted)
		}
	}
	// a revocation joins the set
	names := func(o *ports.UserPermissionOverridesDto) []string {
		out := []string{}
		for _, g := range o.Granted {
			out = append(out, g.Name)
		}
		return out
	}
	path := "/api/v1/users/" + exec + "/permission-overrides"
	if r := f.AuthedJSON(t, http.MethodPatch, path, own, ports.ReplaceUserPermissionOverridesRequest{Granted: names(ov), Revoked: []string{p.Tasks.WorkItems.Manage}}); r.Status != http.StatusOK {
		t.Fatalf("revoke: %d %s", r.Status, r.Body)
	}
	before := w.OverridesOf(t, w.Owner.TenantID, exec)
	ov = w.OverridesFor(t, own, exec)
	if len(ov.Revoked) != 1 || ov.Revoked[0] != p.Tasks.WorkItems.Manage {
		t.Fatalf("revoked = %v, want [%s]", ov.Revoked, p.Tasks.WorkItems.Manage)
	}

	// the form's save: what the read returned, by name, plus fields the route does not have
	for _, body := range []any{
		ports.ReplaceUserPermissionOverridesRequest{Granted: names(ov), Revoked: ov.Revoked},
		hosttest.RawBody(fmt.Sprintf(`{"granted":%s,"revoked":[%q],"overrides_version":%q,"expires_at":"2099-01-01T00:00:00Z"}`, jsonList(names(ov)), p.Tasks.WorkItems.Manage, f.OverridesVersion(t, own, exec))),
	} {
		if r := f.AuthedJSON(t, http.MethodPatch, path, own, body); r.Status != http.StatusOK {
			t.Fatalf("re-send: %d %s", r.Status, r.Body)
		}
		if after := w.OverridesOf(t, w.Owner.TenantID, exec); after != before {
			t.Fatalf("a save that re-sent what the read returned changed the overrides:\n before %s\n after  %s", before, after)
		}
	}
	// a name absent from the save is removed (the replace contract), and re-adding it
	// afterwards is a NEW permanent grant: the time-bound one cannot be rebuilt by hand
	rest := slices.DeleteFunc(names(ov), func(n string) bool { return n == p.Inventory.Catalog.Manage })
	if r := f.AuthedJSON(t, http.MethodPatch, path, own, ports.ReplaceUserPermissionOverridesRequest{Granted: rest, Revoked: ov.Revoked}); r.Status != http.StatusOK {
		t.Fatalf("drop: %d %s", r.Status, r.Body)
	}
	if r := f.AuthedJSON(t, http.MethodPatch, path, own, ports.ReplaceUserPermissionOverridesRequest{Granted: names(ov), Revoked: ov.Revoked}); r.Status != http.StatusOK {
		t.Fatalf("re-add: %d %s", r.Status, r.Body)
	}
	re := w.OverridesFor(t, own, exec)
	for _, g := range re.Granted {
		if g.Name == p.Inventory.Catalog.Manage && !g.ExpiresAt.IsZero() {
			t.Errorf("a re-added grant kept an expiry: %+v", g)
		}
	}
}

func jsonList(in []string) string {
	out := "["
	for i, s := range in {
		if i > 0 {
			out += ","
		}
		out += fmt.Sprintf("%q", s)
	}
	return out + "]"
}

// C1 visibility: only a caller who holds the permission AND may act on the member
// sees the field; everyone else gets the user without it, never an error.
func TestHTTP_C1_OverridesAreShownOnlyToCallersWhoMayChangeThem(t *testing.T) {
	t.Parallel()
	w := hosttest.NewAttackWorld(t)
	norole, exec, exec2 := w.Mid(t, "norole"), w.Mid(t, "exec"), w.Mid(t, "exec2")
	rows := []struct {
		what, who, target string
		want              bool
	}{
		{"the owner reads a junior", "owner", norole, true},
		{"an administrator reads a junior", "admin", exec, true},
		{"a rank-50 holder of the permission reads a rank-99 member", "exec", norole, true},
		{"a peer of the same rank", "exec", exec2, false},
		{"a junior reads a senior", "norole", exec, false},
		{"a member reads their own", "norole", norole, false},
		{"the owner reads their own", "owner", w.Owner.MembershipID, false},
		{"an administrator without update_permissions (tenant.admin revoked)", "adminRO", norole, false},
	}
	for _, r := range rows {
		got := w.OverridesFor(t, w.Tok(t, r.who), r.target)
		if (got != nil) != r.want {
			t.Errorf("%s: overrides shown = %v, want %v", r.what, got != nil, r.want)
		}
	}
	// another company: the member does not exist there (RLS), never a leak
	if resp := w.F.AuthedJSON(t, http.MethodGet, "/api/v1/users/"+norole, w.Victim.AccessToken, nil); resp.Status != http.StatusNotFound {
		t.Errorf("another tenant's owner reads this tenant's member: %d %s, want 404", resp.Status, resp.Body)
	}
	// and the list never carries them
	for _, u := range w.ListUsers(t, w.Owner.AccessToken) {
		if u.PermissionOverrides != nil {
			t.Errorf("the list shows the overrides of %s", u.MembershipID)
		}
	}
}

// C3: the member picker. Active members of the caller's own tenant, by name,
// for whoever may reassign leads; nothing but id, name and designation.
func TestHTTP_C3_MemberSearch(t *testing.T) {
	t.Parallel()
	w := hosttest.NewAttackWorld(t)
	f := w.F
	search := func(tok, qs string) hosttest.HttpResp {
		return f.AuthedJSON(t, http.MethodGet, "/api/v1/users/search"+qs, tok, nil)
	}
	decode := func(r hosttest.HttpResp) ports.SearchMembersResponse {
		t.Helper()
		if r.Status != http.StatusOK {
			t.Fatalf("search: %d %s", r.Status, r.Body)
		}
		var out ports.SearchMembersResponse
		if err := json.Unmarshal(r.Body, &out); err != nil {
			t.Fatalf("decode %s: %v", r.Body, err)
		}
		return out
	}
	ids := func(o ports.SearchMembersResponse) []string {
		out := []string{}
		for _, m := range o.Members {
			out = append(out, m.MembershipID)
		}
		slices.Sort(out)
		return out
	}
	own := w.Owner.AccessToken

	// by name, case-insensitive, substring; two members match "exec"
	got := decode(search(own, "?q=EXEC"))
	if want := []string{w.Mid(t, "exec"), w.Mid(t, "exec2")}; !slices.Equal(ids(got), func() []string { s := slices.Clone(want); slices.Sort(s); return s }()) {
		t.Errorf("q=EXEC returned %v, want %v", ids(got), want)
	}
	for _, m := range got.Members {
		if len(strings.Fields(m.DisplayName)) != 2 {
			t.Errorf("display name %q is not 'first last'", m.DisplayName)
		}
	}
	// nothing but id, name, designation, status: no email, no phone, no person id
	raw := search(own, "?q=exec")
	var generic struct {
		Members []map[string]any `json:"members"`
	}
	if err := json.Unmarshal(raw.Body, &generic); err != nil {
		t.Fatal(err)
	}
	for _, m := range generic.Members {
		for k := range m {
			if k != "membership_id" && k != "display_name" && k != "designation" && k != "status" {
				t.Errorf("the picker returns the field %q", k)
			}
		}
	}
	if strings.Contains(string(raw.Body), "@") || strings.Contains(string(raw.Body), w.Who["exec"].PersonID) {
		t.Errorf("the picker leaks an email or a person id: %s", raw.Body)
	}
	// the email is not searchable (it would leak a mailbox through a name box)
	if m := decode(search(own, "?q=http.test")).Members; len(m) != 0 {
		t.Errorf("a search by email domain returned %d members", len(m))
	}
	// a deactivated member is not offered; another tenant's member is not found
	if m := decode(search(own, "?q=gone")).Members; len(m) != 0 {
		t.Errorf("a deactivated member was offered: %+v", m)
	}
	if m := decode(search(own, "?q=vexec")).Members; len(m) != 0 {
		t.Errorf("another company's member was offered: %+v", m)
	}
	if m := decode(search(w.Victim.AccessToken, "?q=exec")).Members; len(m) != 1 || m[0].MembershipID != w.VExec.MembershipID {
		t.Errorf("the other company's owner got %+v, want only their own vexec", m)
	}
	// LIKE wildcards are plain text
	for _, q := range []string{"%25%25", "_x", "e_ec", "ex%25"} {
		if m := decode(search(own, "?q="+q)).Members; len(m) != 0 {
			t.Errorf("q=%s matched %+v: a wildcard was interpreted", q, m)
		}
	}
	// bounds: 2-100 characters after trimming, limit up to 20
	if r := search(own, "?q=a"); r.Status != http.StatusBadRequest || hosttest.ErrCodeOf(r) != "search_query_too_short" {
		t.Errorf("one character: %d %s", r.Status, r.Body)
	}
	if r := search(own, "?q=%20%20a%20%20"); r.Status != http.StatusBadRequest || hosttest.ErrCodeOf(r) != "search_query_too_short" {
		t.Errorf("one character padded: %d %s", r.Status, r.Body)
	}
	if r := search(own, "?q="+strings.Repeat("a", 101)); r.Status != http.StatusBadRequest || hosttest.ErrCodeOf(r) != "search_query_too_long" {
		t.Errorf("101 characters: %d %s", r.Status, r.Body)
	}
	if r := search(own, ""); r.Status != http.StatusBadRequest {
		t.Errorf("no q: %d %s", r.Status, r.Body)
	}
	// Every member this fixture created carries the fixture's own token in its generated
	// first name, so the token is a query that matches all of them and nothing else.
	everyone := f.Gen(t).Token()
	if n := len(decode(search(own, "?q="+everyone+"&limit=1")).Members); n != 1 {
		t.Errorf("limit=1 returned %d", n)
	}
	if n := len(decode(search(own, "?q="+everyone+"&limit=500")).Members); n > 20 {
		t.Errorf("limit=500 returned %d, want at most 20", n)
	}
	// who may call it: whoever may reassign leads (crm.leads.assign)
	if r := search(w.Tok(t, "sales"), "?q=exec"); r.Status != http.StatusOK {
		t.Errorf("a Sales Manager (may assign leads): %d %s, want 200", r.Status, r.Body)
	}
	if r := search(w.Tok(t, "exec"), "?q=exec"); r.Status != http.StatusForbidden {
		t.Errorf("a Sales Executive (may not assign leads): %d %s, want 403", r.Status, r.Body)
	}
	if r := search("", "?q=exec"); r.Status != http.StatusUnauthorized {
		t.Errorf("no token: %d, want 401", r.Status)
	}
	// a literal route does not shadow a member whose id is a UUID
	if u := f.GetUser(t, own, w.Mid(t, "exec")); u.MembershipID != w.Mid(t, "exec") {
		t.Errorf("GET /users/{id} broke: %+v", u)
	}
}

// C4: a deactivated member can be listed (?status=left) and so found again;
// the default listing is unchanged; the first page carries the chip counts.
func TestHTTP_C4_UsersListStatusFilter(t *testing.T) {
	t.Parallel()
	w := hosttest.NewAttackWorld(t)
	f := w.F
	own := w.Owner.AccessToken
	list := func(tok, qs string) (ports.ListUsersResponse, hosttest.HttpResp) {
		r := f.AuthedJSON(t, http.MethodGet, "/api/v1/users"+qs, tok, nil)
		var out ports.ListUsersResponse
		if r.Status == http.StatusOK {
			if err := json.Unmarshal(r.Body, &out); err != nil {
				t.Fatalf("decode %s: %v", r.Body, err)
			}
		}
		return out, r
	}
	idsOf := func(o ports.ListUsersResponse) []string {
		out := []string{}
		for _, u := range o.Users {
			out = append(out, u.MembershipID)
		}
		slices.Sort(out)
		return out
	}
	sorted := func(in ...string) []string { slices.Sort(in); return in }

	def, _ := list(own, "?page_size=200")
	act, _ := list(own, "?status=active&page_size=200")
	if !slices.Equal(idsOf(def), idsOf(act)) {
		t.Fatalf("the default listing differs from ?status=active")
	}
	for _, u := range def.Users {
		if u.Status != "active" {
			t.Errorf("the default listing holds %s (%s)", u.MembershipID, u.Status)
		}
	}
	inact, _ := list(own, "?status=left&page_size=200")
	if want := sorted(w.Gone.MembershipID, w.GoneOwner.MembershipID); !slices.Equal(idsOf(inact), want) {
		t.Errorf("left = %v, want %v", idsOf(inact), want)
	}
	for _, u := range inact.Users {
		if u.Status != "left" || u.PermissionOverrides != nil {
			t.Errorf("left row %+v", u)
		}
	}
	all, _ := list(own, "?status=all&page_size=200")
	if want := sorted(append(idsOf(def), w.Gone.MembershipID, w.GoneOwner.MembershipID)...); !slices.Equal(idsOf(all), want) {
		t.Errorf("all = %v, want %v", idsOf(all), want)
	}
	// counts: first page only, the whole tenant whatever the filter
	for _, qs := range []string{"?page_size=200", "?status=left&page_size=1", "?status=all&page_size=200"} {
		got, _ := list(own, qs)
		if got.StatusCounts == nil || got.StatusCounts.Active != len(def.Users) || got.StatusCounts.Left != 2 {
			t.Errorf("%s: status_counts = %+v, want active %d left 2", qs, got.StatusCounts, len(def.Users))
		}
	}
	first, _ := list(own, "?status=all&page_size=2")
	if !first.HasMore || first.NextCursor == "" {
		t.Fatalf("page 1 has no next cursor: %+v", first)
	}
	second, _ := list(own, "?status=all&page_size=200&cursor="+first.NextCursor)
	if second.StatusCounts != nil {
		t.Errorf("a later page repeats the counts: %+v", second.StatusCounts)
	}
	if len(second.Users)+len(first.Users) != len(all.Users) {
		t.Errorf("paging lost rows: %d + %d != %d", len(first.Users), len(second.Users), len(all.Users))
	}
	// a bad filter, and another company never sees these rows
	if _, r := list(own, "?status=deleted"); r.Status != http.StatusBadRequest || hosttest.ErrCodeOf(r) != "invalid_status_filter" {
		t.Errorf("?status=deleted: %d %s", r.Status, r.Body)
	}
	if v, _ := list(w.Victim.AccessToken, "?status=all&page_size=200"); len(v.Users) != 2 || v.StatusCounts.Left != 0 {
		t.Errorf("the other company sees %d users, counts %+v", len(v.Users), v.StatusCounts)
	}
	// the point of the filter: the member can be found and reactivated, then listed as active
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users/"+w.Gone.MembershipID+"/reactivate", own, nil); r.Status != http.StatusCreated {
		t.Fatalf("reactivate: %d %s", r.Status, r.Body)
	}
	inact, _ = list(own, "?status=left&page_size=200")
	back, _ := list(own, "?page_size=200")
	if slices.Contains(idsOf(inact), w.Gone.MembershipID) || !slices.Contains(idsOf(back), w.Gone.MembershipID) || back.StatusCounts.Left != 1 {
		t.Errorf("after reactivation: left %v, counts %+v", idsOf(inact), back.StatusCounts)
	}
}

// familyOf reads the family_id claim of an access token (the session it belongs to).
func familyOf(t *testing.T, token string) string {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("not a JWT: %q", token)
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	var c struct {
		FamilyID string `json:"family_id"`
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatalf("payload: %v", err)
	}
	return c.FamilyID
}

// I1: "sign out other devices" keeps the device that asked.
func TestHTTP_I1_SignOutOtherDevicesKeepsThisOne(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "i1")
	m := f.CreateMember(t, owner, "i1dev")
	phone, laptop, tablet := f.LoginToken(t, m.Email, m.Password), f.LoginToken(t, m.Email, m.Password), f.LoginToken(t, m.Email, m.Password)
	famPhone, famLaptop, famTablet := familyOf(t, phone), familyOf(t, laptop), familyOf(t, tablet)
	if famPhone == "" || famPhone == famLaptop || famLaptop == famTablet {
		t.Fatalf("each login must carry its own family_id, got %q %q %q", famPhone, famLaptop, famTablet)
	}
	// One device at a time (ADR 0068 D15): each sign-in ended the one before it, so the tablet's is the one session
	// and the other two devices are already signed out.
	for name, tok := range map[string]string{"phone": phone, "laptop": laptop} {
		if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/auth/sessions", tok, nil); r.Status != http.StatusUnauthorized || hosttest.ErrCodeOf(r) != "session_replaced" {
			t.Fatalf("the %s after the tablet signed in: %d %s, want 401 session_replaced", name, r.Status, r.Body)
		}
	}
	if got := f.SessionIDs(t, tablet); len(got) != 1 || got[0] != famTablet {
		t.Fatalf("sessions = %v, want only the tablet's %s", got, famTablet)
	}

	// a body that does not parse must not read as "everything"
	if r := f.AuthedJSON(t, http.MethodDelete, "/api/v1/auth/sessions", tablet, hosttest.RawBody(`{"except_current":"true"}`)); r.Status != http.StatusBadRequest {
		t.Fatalf("a malformed body: %d %s, want 400", r.Status, r.Body)
	}
	if got := f.SessionIDs(t, tablet); len(got) != 1 {
		t.Fatalf("a refused call revoked sessions: %v", got)
	}

	// "sign out my other devices" keeps this one; with one device there is no other to end
	r := f.AuthedJSON(t, http.MethodDelete, "/api/v1/auth/sessions", tablet, ports.RevokeAllSessionsRequest{ExceptCurrent: true})
	var out ports.RevokeAllSessionsResponse
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &out) != nil || out.RevokedCount != 0 {
		t.Fatalf("except current: %d %s, want 200 revoked_count 0 (the kept session is not counted)", r.Status, r.Body)
	}
	got := f.SessionIDs(t, tablet)
	if len(got) != 1 || got[0] != famTablet {
		t.Fatalf("sessions after = %v, want only this device's %s", got, famTablet)
	}
	// without the flag it is everything, this device included (unchanged behaviour)
	r = f.AuthedJSON(t, http.MethodDelete, "/api/v1/auth/sessions", tablet, nil)
	if r.Status != http.StatusOK || json.Unmarshal(r.Body, &out) != nil || out.RevokedCount != 1 {
		t.Fatalf("revoke all: %d %s, want 200 revoked_count 1", r.Status, r.Body)
	}
	// This device included: its access token is refused at once (review PSR-M3).
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/auth/sessions", tablet, nil); r.Status != http.StatusUnauthorized || hosttest.ErrCodeOf(r) != "session_replaced" {
		t.Fatalf("this device after revoke-all: %d %s, want 401 session_replaced", r.Status, r.Body)
	}
}

// A refreshed token names the same session.
func TestHTTP_I1_RefreshKeepsTheFamilyClaim(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "i1r")
	before := familyOf(t, owner.AccessToken)
	if before == "" {
		t.Fatal("the login token names no session")
	}
	status, lr := f.MustRefresh(t, owner.RefreshToken)
	if status != http.StatusOK {
		t.Fatalf("refresh: %d", status)
	}
	if after := familyOf(t, lr.AccessToken); after != before {
		t.Errorf("family after refresh = %q, want %q", after, before)
	}
}

// I7: a blank audit reason opens nothing; a padded one is stored trimmed.
func TestHTTP_I7_ImpersonationReasonIsMeasuredAfterTrimming(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	tenantA := f.RegisterAndLogin(t, "i7")
	platformTok := f.MintPlatformToken(t, "")
	open := func(reason string) hosttest.HttpResp {
		return f.AuthedJSON(t, http.MethodPost, "/api/v1/platform/impersonation/sessions", platformTok,
			ports.CreateImpersonationSessionRequest{TargetTenantID: tenantA.TenantID, Reason: reason})
	}
	for _, blank := range []string{strings.Repeat(" ", 10), strings.Repeat(" ", 50), "   short    "} {
		if r := open(blank); r.Status != http.StatusUnprocessableEntity || hosttest.ErrCodeOf(r) != ports.ErrCodeImpersonationInvalid {
			t.Errorf("reason %q: %d %s, want 422 impersonation_invalid", blank, r.Status, r.Body)
		}
	}
	list := f.AuthedJSON(t, http.MethodGet, "/api/v1/platform/impersonation/sessions", platformTok, nil)
	var sessions ports.ListImpersonationSessionsResponse
	if err := json.Unmarshal(list.Body, &sessions); err != nil || len(sessions.Sessions) != 0 {
		t.Fatalf("a refused reason opened a session: %s (%v)", list.Body, err)
	}
	if r := open("   investigating ticket 4711   "); r.Status != http.StatusCreated {
		t.Fatalf("a padded reason of real length: %d %s, want 201", r.Status, r.Body)
	}
	list = f.AuthedJSON(t, http.MethodGet, "/api/v1/platform/impersonation/sessions", platformTok, nil)
	if err := json.Unmarshal(list.Body, &sessions); err != nil || len(sessions.Sessions) != 1 || sessions.Sessions[0].Reason != "investigating ticket 4711" {
		t.Fatalf("the stored reason is not trimmed: %s (%v)", list.Body, err)
	}
}

// I5: names are trimmed before they are measured and stored trimmed; a full
// replace that re-sends an unchanged stored value (even one stored with padding
// before this rule) stays accepted.
func TestHTTP_I5_NamesAreStoredTrimmed(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "i5")

	// a person created with padded names
	suffix := ids.NewV7().String()
	suffix = suffix[len(suffix)-8:]
	resp := f.AuthedJSON(t, http.MethodPost, "/api/v1/users", owner.AccessToken, ports.CreateUserRequest{
		Email: "i5-" + suffix + "@http.test", Password: "Member-Pass-2026!" + suffix, FirstName: "  Ravi ", LastName: "\tKumar  "})
	if resp.Status != http.StatusCreated {
		t.Fatalf("create: %d %s", resp.Status, resp.Body)
	}
	var cu ports.CreateUserResponse
	if err := json.Unmarshal(resp.Body, &cu); err != nil {
		t.Fatal(err)
	}
	if u := f.GetUser(t, owner.AccessToken, cu.MembershipID); u.FirstName != "Ravi" || u.LastName != "Kumar" {
		t.Errorf("stored names = %q %q, want them trimmed", u.FirstName, u.LastName)
	}
	// 100 characters of name plus padding fits (the limit is measured after trimming)
	long := strings.Repeat("n", 100)
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users", owner.AccessToken, ports.CreateUserRequest{
		Email: "i5b-" + suffix + "@http.test", Password: "Member-Pass-2026!" + suffix, FirstName: "   " + long + "   ", LastName: "K"}); r.Status != http.StatusCreated {
		t.Errorf("100 characters padded with spaces: %d %s, want 201", r.Status, r.Body)
	}
	// a blank name is still refused
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/users", owner.AccessToken, ports.CreateUserRequest{
		Email: "i5c-" + suffix + "@http.test", Password: "Member-Pass-2026!" + suffix, FirstName: "    ", LastName: "K"}); r.Status != http.StatusUnprocessableEntity {
		t.Errorf("a blank first name: %d %s, want 422", r.Status, r.Body)
	}

	// the company: a padded rename is stored trimmed
	path := "/api/v1/tenants/" + owner.TenantID + "/profile"
	if r := f.AuthedJSON(t, http.MethodPatch, path, owner.AccessToken, ports.UpdateTenantProfileRequest{LegalName: "  Padded Legal Pvt Ltd ", DisplayName: " Padded "}); r.Status != http.StatusOK {
		t.Fatalf("rename: %d %s", r.Status, r.Body)
	}
	tenantNames := func() (string, string) {
		r := f.AuthedJSON(t, http.MethodGet, "/api/v1/tenants/"+owner.TenantID, owner.AccessToken, nil)
		var tn ports.TenantDto
		if err := json.Unmarshal(r.Body, &tn); err != nil || r.Status != http.StatusOK {
			t.Fatalf("get tenant: %d %s (%v)", r.Status, r.Body, err)
		}
		return tn.LegalName, tn.DisplayName
	}
	if l, d := tenantNames(); l != "Padded Legal Pvt Ltd" || d != "Padded" {
		t.Errorf("stored company names = %q / %q, want them trimmed", l, d)
	}
	// a company stored with padding (before the rule) accepts its own values back, untouched
	identitytest.EditTenant(t.Context(), t, f.Pool, tenancy.ID(owner.TenantID), func(p *db.UpdateTenantParams) {
		p.LegalName, p.DisplayName = " Legacy Legal ", " Legacy "
	})
	if r := f.AuthedJSON(t, http.MethodPatch, path, owner.AccessToken, ports.UpdateTenantProfileRequest{LegalName: " Legacy Legal ", DisplayName: " Legacy "}); r.Status != http.StatusOK {
		t.Errorf("re-sending the stored, padded values: %d %s, want it accepted", r.Status, r.Body)
	}
	if l, d := tenantNames(); l != " Legacy Legal " || d != " Legacy " {
		t.Errorf("an untouched save rewrote the stored names: %q / %q", l, d)
	}
}

// C7 + I6: invalid_slug and invalid_email name their field (the status and the
// code are unchanged).
func TestHTTP_C7_I6_InvalidEmailNamesItsField(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "i6")
	decodeErr := func(r hosttest.HttpResp) ports.ErrorResponse {
		t.Helper()
		var er ports.ErrorResponse
		if err := json.Unmarshal(r.Body, &er); err != nil {
			t.Fatalf("decode %s: %v", r.Body, err)
		}
		return er
	}
	want := func(what string, r hosttest.HttpResp, field string) {
		t.Helper()
		er := decodeErr(r)
		if r.Status != http.StatusBadRequest || er.Error != "invalid_email" || len(er.Errors[field]) != 1 || er.Errors[field][0] != "invalid_email" {
			t.Errorf("%s: %d %s, want 400 invalid_email with errors{%s:[invalid_email]}", what, r.Status, r.Body, field)
		}
	}
	for _, bad := range []string{"a..b@x.com", ".a@x.com", "a,b@x.com", "not-an-email"} {
		want("add member "+bad, f.AuthedJSON(t, http.MethodPost, "/api/v1/users", owner.AccessToken,
			ports.CreateUserRequest{Email: bad, Password: "Member-Pass-2026!x", FirstName: "A", LastName: "B"}), "email")
		want("request an email change "+bad, f.AuthedJSON(t, http.MethodPost, "/api/v1/email-change-requests", owner.AccessToken,
			ports.CreateEmailChangeRequestRequest{NewEmail: bad, Reason: "new address"}), "new_email")
	}
}

// M1: the profile fields have a server cap (designation and department 120, status
// message 280, characters after trimming): too_long, named, nothing written.
func TestHTTP_M1_ProfileFieldsAreCapped(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "m1")
	m := f.CreateMember(t, owner, "m1member")
	path := "/api/v1/users/" + m.MembershipID + "/profile"
	save := func(d, dep, sm string) hosttest.HttpResp {
		return f.AuthedJSON(t, http.MethodPatch, path, owner.AccessToken, ports.UpdateUserProfileRequest{Designation: d, Department: dep, StatusMessage: sm})
	}
	// the department is 120 two-byte characters: the cap counts characters, not bytes
	if r := save("  "+strings.Repeat("d", 120)+"  ", strings.Repeat("é", 120), strings.Repeat("s", 280)); r.Status != http.StatusOK {
		t.Fatalf("every field at its cap (one padded with spaces): %d %s, want 200", r.Status, r.Body)
	}
	for _, c := range []struct{ field, d, dep, sm string }{
		{"designation", strings.Repeat("d", 121), "", ""},
		{"department", "", strings.Repeat("p", 121), ""},
		{"status_message", "", "", strings.Repeat("s", 281)},
		{"designation", strings.Repeat("é", 121), "", ""}, // 121 characters
	} {
		r := save(c.d, c.dep, c.sm)
		var er ports.ErrorResponse
		if err := json.Unmarshal(r.Body, &er); err != nil || r.Status != http.StatusUnprocessableEntity || er.Error != "user_invalid" || len(er.Errors[c.field]) != 1 || er.Errors[c.field][0] != "too_long" {
			t.Errorf("%s over its cap: %d %s, want 422 user_invalid errors{%s:[too_long]}", c.field, r.Status, r.Body, c.field)
		}
	}
	u := f.GetUser(t, owner.AccessToken, m.MembershipID)
	if u.Designation != strings.Repeat("d", 120) || u.StatusMessage != strings.Repeat("s", 280) {
		t.Errorf("a refused save changed the stored profile: %q / %q", u.Designation, u.StatusMessage)
	}
	// a stored value over the cap (from before the cap) is accepted when re-sent unchanged
	long := strings.Repeat("L", 200)
	identitytest.SetMembershipDesignation(t.Context(), t, f.Pool, m.MembershipID, long)
	if r := save(long, strings.Repeat("p", 120), strings.Repeat("s", 280)); r.Status != http.StatusOK {
		t.Errorf("re-sending a stored overlong value unchanged: %d %s, want 200", r.Status, r.Body)
	}
}

// Item 9: a GSTIN whose embedded PAN is not the supplied PAN names the field
// (it used to be a field-less 422 tenant_invalid), and nothing is written.
func TestHTTP_GSTPANMismatchNamesItsField(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	owner := f.RegisterAndLogin(t, "gstpan")
	path := "/api/v1/tenants/" + owner.TenantID + "/statutory"
	save := func(gstin, pan string) hosttest.HttpResp {
		return f.AuthedJSON(t, http.MethodPatch, path, owner.AccessToken,
			map[string]any{"gst_number": gstin, "pan_number": pan})
	}
	if r := save("29ABCPE1234F1Z5", "ABCPE1234F"); r.Status != http.StatusOK {
		t.Fatalf("matching GSTIN and PAN: %d %s, want 200", r.Status, r.Body)
	}
	r := save("29ABCPE1234F1Z5", "ZZZPZ9999G")
	var er ports.ErrorResponse
	if err := json.Unmarshal(r.Body, &er); err != nil || r.Status != http.StatusUnprocessableEntity || er.Error != "tenant_invalid" ||
		len(er.Errors) != 1 || len(er.Errors["pan_number"]) != 1 || er.Errors["pan_number"][0] != "gstin_pan_mismatch" {
		t.Fatalf("mismatch: %d %s, want 422 tenant_invalid errors{pan_number:[gstin_pan_mismatch]}", r.Status, r.Body)
	}
	if strings.Contains(string(r.Body), "ZZZPZ9999G") || strings.Contains(string(r.Body), "ABCPE1234F") {
		t.Errorf("the refusal echoes a statutory number: %s", r.Body)
	}
	// a GSTIN alone, or a PAN alone, is not a mismatch
	if r := save("29ABCPE1234F1Z5", ""); r.Status != http.StatusOK {
		t.Errorf("GSTIN without a PAN: %d %s, want 200", r.Status, r.Body)
	}
	if r := save("", "ZZZPZ9999G"); r.Status != http.StatusOK {
		t.Errorf("PAN without a GSTIN: %d %s, want 200", r.Status, r.Body)
	}
}

// Identity fix round 2 (M1, M2): bytes a database cannot store in a query string are
// a 400 on every route. This runs behind the REAL public chain (buildPublicChain):
// the refusal is a chain middleware, not a handler's job.
func TestHTTP_FixRound2_BadBytesInAQueryAre400OnEveryRoute(t *testing.T) {
	t.Parallel()
	f, _ := hosttest.NewHTTPChainFixture(t, nil)
	own := f.RegisterAndLogin(t, "badq").AccessToken
	for _, route := range []string{"/api/v1/users/search?q=", "/api/v1/inventory/products?search=", "/api/v1/users?cursor=", "/api/v1/roles?x="} {
		for name, v := range map[string]string{"NUL at the start": "%00ab", "NUL at the end": "ab%00", "invalid UTF-8": "%ff%fe", "a truncated sequence": "ex%c3"} {
			r := f.AuthedJSON(t, http.MethodGet, route+v, own, nil)
			if r.Status != http.StatusBadRequest || hosttest.ErrorCode(t, r.Body) != "invalid_query" {
				t.Errorf("%s%s (%s): %d %s, want 400 invalid_query", route, v, name, r.Status, r.Body)
			}
		}
	}
	// readable queries are untouched, Hindi included
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/users/search?q=%E0%A4%B0%E0%A4%BE%E0%A4%AE", own, nil); r.Status != http.StatusOK {
		t.Errorf("a Hindi search: %d %s, want 200", r.Status, r.Body)
	}
	// an anonymous route is covered too: the refusal comes before authentication
	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/tenants/check-slug?slug=%00", "", nil); r.Status != http.StatusBadRequest || hosttest.ErrorCode(t, r.Body) != "invalid_query" {
		t.Errorf("an anonymous route with NUL: %d %s, want 400 invalid_query", r.Status, r.Body)
	}
}

// Identity fix round 2 (M3, M5): a character limit counts characters, and a misspelt
// key in an optional body is refused.
func TestHTTP_FixRound2_CharacterLimitsAndStrictOptionalBodies(t *testing.T) {
	t.Parallel()
	w := hosttest.NewAttackWorld(t)
	f := w.F
	own := w.Owner.AccessToken

	// M3: a 7-character Hindi reason (21 bytes, under the 10-character floor) is a
	// refusal, not a 500 from the column's CHECK; 10 characters (30 bytes) is accepted.
	p := permission.IdentityPermissions
	short := f.AuthedJSON(t, http.MethodPost, "/api/v1/permission-requests", w.Tok(t, "exec"), ports.CreatePermissionRequestRequest{Permission: p.Users.View, Reason: strings.Repeat("अ", 7)})
	if short.Status < 400 || short.Status >= 500 {
		t.Errorf("a 7-character Hindi reason: %d %s, want a 4xx refusal", short.Status, short.Body)
	}
	ok := f.AuthedJSON(t, http.MethodPost, "/api/v1/permission-requests", w.Tok(t, "exec"), ports.CreatePermissionRequestRequest{Permission: p.Users.View, Reason: strings.Repeat("अ", 10)})
	if ok.Status != http.StatusCreated {
		t.Fatalf("a 10-character Hindi reason: %d %s, want 201", ok.Status, ok.Body)
	}

	// M5: a misspelt key in an optional body is refused, and nothing happens.
	var cr ports.CreatePermissionRequestResponse
	if err := json.Unmarshal(ok.Body, &cr); err != nil {
		t.Fatal(err)
	}
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/permission-requests/"+cr.RequestID+"/approve", own, hosttest.RawBody(`{"decisionReason":"fine"}`)); r.Status != http.StatusBadRequest || hosttest.ErrorCode(t, r.Body) != "invalid_body" {
		t.Errorf("approve with a misspelt key: %d %s, want 400 invalid_body", r.Status, r.Body)
	}
	g := f.AuthedJSON(t, http.MethodGet, "/api/v1/permission-requests/"+cr.RequestID, own, nil)
	var d ports.PermissionRequestDto
	if err := json.Unmarshal(g.Body, &d); err != nil || d.State != "pending" {
		t.Errorf("after the refused approve the request is %q (%v), want pending", d.State, err)
	}
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/permission-requests/"+cr.RequestID+"/approve", own, nil); r.Status != http.StatusOK {
		t.Errorf("approve with no body: %d %s, want it to succeed", r.Status, r.Body)
	}
}
