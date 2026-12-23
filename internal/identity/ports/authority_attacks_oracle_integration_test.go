//go:build integration

// arch-test:no-timeout-needed — newHTTPFixtureAt → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// Attack suite, goal 8: learn what one may not see from the DIFFERENCE between
// "does not exist" and "exists but not yours". For each pair of requests the
// whole response (status, error code, message) must be identical.

package ports_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// shape is the part of a response an attacker can compare: status, code, message.
func shape(t *testing.T, r hosttest.HttpResp) string {
	t.Helper()
	var er ports.ErrorResponse
	if len(r.Body) > 0 {
		er = hosttest.DecodeError(t, r.Body)
	}
	return fmt.Sprintf("%d %s %q", r.Status, er.Error, er.Message)
}

// sameShape fails when any two responses differ.
func sameShape(t *testing.T, what string, labelled map[string]hosttest.HttpResp) {
	t.Helper()
	var first, firstLabel string
	for label, r := range labelled {
		got := shape(t, r)
		if first == "" {
			first, firstLabel = got, label
			continue
		}
		if got != first {
			t.Errorf("%s: %q answers %s but %q answers %s — the difference is an oracle", what, label, got, firstLabel, first)
		}
	}
}

// (The nil UUID and a manager id equal to the subordinate are refused as malformed input,
// 400 / 422, before any lookup, for every caller alike; they say nothing about the data.)
//
// TestAttack_Oracles_ForeignAndMissingIdsAnswerIdentically is goal 8 for ids of
// other tenants: on every identity-side id route the answer for another tenant's
// id equals the answer for an id that exists nowhere (ADR 0044), for a caller
// with full authority in their own tenant.
func TestAttack_Oracles_ForeignAndMissingIdsAnswerIdentically(t *testing.T) {
	t.Parallel()
	w := hosttest.NewAttackWorld(t)
	f := w.F
	adm := w.Tok(t, "admin")
	vRole := f.RoleIDByName(t, w.Victim.AccessToken, role.SystemRoles.Tenant.SalesExecutive)
	vReq := func() string {
		_, id := f.RequestElevation(t, w.VExecToken(t), permission.IdentityPermissions.Users.View)
		return id
	}()
	missing := ids.NewV7().String()
	execRole := w.Roles[role.SystemRoles.Tenant.SalesExecutive]
	for _, rt := range hosttest.MemberIDRoutes(execRole) {
		sameShape(t, "member route "+rt.What, map[string]hosttest.HttpResp{
			"another tenant's member": f.AuthedJSON(t, rt.Method, fmt.Sprintf(rt.Tmpl, w.VExec.MembershipID), adm, rt.Body),
			"a random id":             f.AuthedJSON(t, rt.Method, fmt.Sprintf(rt.Tmpl, missing), adm, rt.Body),
		})
	}
	for _, rt := range hosttest.RoleIDRoutes() {
		sameShape(t, "role route "+rt.What, map[string]hosttest.HttpResp{
			"another tenant's role": f.AuthedJSON(t, rt.Method, fmt.Sprintf(rt.Tmpl, vRole), adm, rt.Body),
			"a random id":           f.AuthedJSON(t, rt.Method, fmt.Sprintf(rt.Tmpl, missing), adm, rt.Body),
		})
	}
	for _, c := range []struct{ what, method, tmpl string }{
		{"get member", http.MethodGet, "/api/v1/users/%s"}, {"get role", http.MethodGet, "/api/v1/roles/%s"},
	} {
		foreign := w.VExec.MembershipID
		if c.what == "get role" {
			foreign = vRole
		}
		sameShape(t, c.what, map[string]hosttest.HttpResp{
			"foreign": f.AuthedJSON(t, c.method, fmt.Sprintf(c.tmpl, foreign), adm, nil),
			"missing": f.AuthedJSON(t, c.method, fmt.Sprintf(c.tmpl, missing), adm, nil),
		})
	}
	for _, c := range []struct {
		what, method, tmpl string
		body               any
	}{
		{"get request", http.MethodGet, "/api/v1/permission-requests/%s", nil},
		{"approve request", http.MethodPost, "/api/v1/permission-requests/%s/approve", ports.ApprovePermissionRequestRequest{DecisionReason: "oracle"}},
		{"deny request", http.MethodPost, "/api/v1/permission-requests/%s/deny", ports.DenyPermissionRequestRequest{DecisionReason: "oracle"}},
		{"cancel request", http.MethodPost, "/api/v1/permission-requests/%s/cancel", nil},
	} {
		sameShape(t, c.what+" (another tenant's request)", map[string]hosttest.HttpResp{
			"another tenant's request": f.AuthedJSON(t, c.method, fmt.Sprintf(c.tmpl, vReq), adm, c.body),
			"a random id":              f.AuthedJSON(t, c.method, fmt.Sprintf(c.tmpl, missing), adm, c.body),
		})
	}
	// and nothing the probes did changed either tenant
	if got := w.SnapshotRequests(t); got != "" {
		t.Errorf("a probe left a pending request in the owner's queue: %s", got)
	}
}

// TestAttack_Oracles_RequestsOfOthersAreIndistinguishableFromMissingOnes is goal 8
// for permission requests inside the tenant: a caller who may neither decide nor
// see a request gets the SAME answer as for a request that does not exist, on get,
// approve, deny and cancel, and whatever the request's state (pending, approved,
// denied, cancelled).
func TestAttack_Oracles_RequestsOfOthersAreIndistinguishableFromMissingOnes(t *testing.T) {
	t.Parallel()
	w := hosttest.NewAttackWorld(t)
	f := w.F
	p := permission.IdentityPermissions
	pending := w.SubmitFor(t, "exec2", p.Inventory.Catalog.Manage)
	approved := w.SubmitFor(t, "exec2", p.Users.View)
	denied := w.SubmitFor(t, "exec2", p.Roles.View)
	cancelled := w.SubmitFor(t, "exec2", p.Crm.Leads.Read)
	if r := f.ApproveRequest(t, w.Tok(t, "admin"), approved); r.Status != http.StatusOK {
		t.Fatalf("approve: %d %s", r.Status, r.Body)
	}
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/permission-requests/"+denied+"/deny", w.Tok(t, "admin"), ports.DenyPermissionRequestRequest{DecisionReason: "no"}); r.Status != http.StatusOK {
		t.Fatalf("deny: %d %s", r.Status, r.Body)
	}
	w.Relogin(t, "exec2") // the approval above ended exec2's old token (stamp evicted at commit)
	if r := f.AuthedJSON(t, http.MethodPost, "/api/v1/permission-requests/"+cancelled+"/cancel", w.Tok(t, "exec2"), nil); r.Status != http.StatusOK {
		t.Fatalf("cancel: %d %s", r.Status, r.Body)
	}
	missing := ids.NewV7().String()
	calls := []struct {
		what, method, tmpl string
		body               any
	}{
		{"get", http.MethodGet, "/api/v1/permission-requests/%s", nil},
		{"approve", http.MethodPost, "/api/v1/permission-requests/%s/approve", ports.ApprovePermissionRequestRequest{DecisionReason: "oracle"}},
		{"deny", http.MethodPost, "/api/v1/permission-requests/%s/deny", ports.DenyPermissionRequestRequest{DecisionReason: "oracle"}},
		{"cancel", http.MethodPost, "/api/v1/permission-requests/%s/cancel", nil},
	}
	// callers who are neither the requester nor entitled to decide: peer, role-less, custom, a non-manager above the requester
	for _, who := range []string{"exec", "norole", "custom", "sales", "senior", "hr"} {
		for _, c := range calls {
			sameShape(t, who+" "+c.what, map[string]hosttest.HttpResp{
				"a missing request":   f.AuthedJSON(t, c.method, fmt.Sprintf(c.tmpl, missing), w.Tok(t, who), c.body),
				"a pending request":   f.AuthedJSON(t, c.method, fmt.Sprintf(c.tmpl, pending), w.Tok(t, who), c.body),
				"an approved request": f.AuthedJSON(t, c.method, fmt.Sprintf(c.tmpl, approved), w.Tok(t, who), c.body),
				"a denied request":    f.AuthedJSON(t, c.method, fmt.Sprintf(c.tmpl, denied), w.Tok(t, who), c.body),
				"a cancelled request": f.AuthedJSON(t, c.method, fmt.Sprintf(c.tmpl, cancelled), w.Tok(t, who), c.body),
			})
		}
	}
	// the approval of exec2's request by the admin rotated exec2's stamp; nothing else may have moved
	if g := f.AuthedJSON(t, http.MethodGet, "/api/v1/permission-requests/"+pending, w.Owner.AccessToken, nil); g.Status != http.StatusOK {
		t.Errorf("the pending request was disturbed: %d %s", g.Status, g.Body)
	}
}

// TestAttack_Oracles_ManagerRouteLeaksNothingAboutTheChain is goal 8 for the
// reporting chain: a caller who may not act on the subordinate is refused on that
// before the proposed manager is looked at, so every manager id, whether it
// names an active member, a more senior one, an inactive one, another tenant's
// member, or nothing at all, gets the same answer.
func TestAttack_Oracles_ManagerRouteLeaksNothingAboutTheChain(t *testing.T) {
	t.Parallel()
	w := hosttest.NewAttackWorld(t)
	f := w.F
	senior := w.Mid(t, "senior") // "sales" does not outrank the Senior Manager
	for _, who := range []string{"sales", "hr", "lead", "exec"} {
		put := func(managerID string) hosttest.HttpResp {
			return f.AuthedJSON(t, http.MethodPut, "/api/v1/users/"+senior+"/manager", w.Tok(t, who), ports.AssignUserManagerRequest{ManagerID: managerID})
		}
		sameShape(t, who+" sets the manager of a senior", map[string]hosttest.HttpResp{
			"a missing id":       put(ids.NewV7().String()),
			"an owner":           put(w.Owner.MembershipID),
			"an administrator":   put(w.Mid(t, "admin")),
			"an inactive member": put(w.Gone.MembershipID),
			"another tenant's":   put(w.VExec.MembershipID),
			"themselves":         put(w.Mid(t, who)),
			"a junior":           put(w.Mid(t, "norole")),
			"another junior":     put(w.Mid(t, "exec2")),
		})
		del := f.AuthedJSON(t, http.MethodDelete, "/api/v1/users/"+senior+"/manager", w.Tok(t, who), nil)
		if del.Status != http.StatusForbidden {
			t.Errorf("%s clears a senior's manager: %d %s, want 403", who, del.Status, del.Body)
		}
	}
}
