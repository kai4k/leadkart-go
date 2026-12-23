//go:build integration

// arch-test:no-timeout-needed — newHTTPFixtureAt → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally + testcontainers wait strategy bounds
// container startup; per-request HTTP uses t.Context() (auto-canceled on test end).

// Attack suite, goals 1, 4 and 8 through the permission-request routes: obtain
// tenant.admin (or any permission one may not hold) by asking for it, by having
// someone approve it, or by approving it oneself.

package ports_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// TestAttack_Requests_NothingUnrequestableIsEverSubmitted is goal 1 through the
// submit route: tenant.admin, every platform-reserved name, unknown and odd names
// are refused for every persona, and no request row appears (the owner's queue
// is part of the snapshot). A member with no role cannot ask at all.
func TestAttack_Requests_NothingUnrequestableIsEverSubmitted(t *testing.T) {
	t.Parallel()
	w := hosttest.NewAttackWorld(t)
	p := permission.IdentityPermissions
	names := []string{p.Meta.TenantAdmin, p.Platform.TenantsView, p.Platform.TenantsManage, p.Platform.UsersManage, p.Platform.RolesManage,
		p.Platform.ImpersonationManage, p.Platform.TenantsOwnership, p.Tenants.Suspend, p.PlatformLeadEntitlements.Manage}
	var rows []hosttest.Attack
	for _, actor := range []string{"admin", "office", "adminRO", "senior", "sales", "hr", "lead", "exec", "exec2"} {
		for _, name := range names {
			rows = append(rows, hosttest.Attack{Who: actor, What: "request " + name, Method: http.MethodPost, Path: "/api/v1/permission-requests",
				Body:   ports.CreatePermissionRequestRequest{Permission: name, Reason: hosttest.ElevationReason},
				Status: http.StatusUnprocessableEntity, Code: "permission_not_requestable"})
		}
		for _, bad := range []string{"", "no.such.permission", "TENANT.ADMIN"} {
			rows = append(rows, hosttest.Attack{Who: actor, What: fmt.Sprintf("request %q", bad), Method: http.MethodPost, Path: "/api/v1/permission-requests",
				Body: ports.CreatePermissionRequestRequest{Permission: bad, Reason: hosttest.ElevationReason}, Status: http.StatusUnprocessableEntity})
		}
		for _, days := range []int{-1, 100000} {
			rows = append(rows, hosttest.Attack{Who: actor, What: fmt.Sprintf("request for %d days", days), Method: http.MethodPost, Path: "/api/v1/permission-requests",
				Body: ports.CreatePermissionRequestRequest{Permission: p.Inventory.Catalog.Manage, DurationDays: days, Reason: hosttest.ElevationReason}, Status: http.StatusUnprocessableEntity})
		}
	}
	// no role, no identity.meta.request_permission_elevation
	for _, nobody := range []string{"norole", "custom"} {
		rows = append(rows, hosttest.Attack{Who: nobody, What: "request anything", Method: http.MethodPost, Path: "/api/v1/permission-requests",
			Body: ports.CreatePermissionRequestRequest{Permission: p.Inventory.Catalog.Manage, Reason: hosttest.ElevationReason}, Status: http.StatusForbidden, Code: "forbidden"})
	}
	w.AssertGrouped(t, rows)
}

// TestAttack_Requests_ApprovalIsTheCeilingOfTheApprover is goals 1 and 4 through
// approve and deny: exec2 (a Sales Executive whose manager is the Team Lead) asks
// for two requestable names. Everyone who is not entitled to decide is told the
// request does not exist; the one entitled approver who does not hold the name is
// refused on the ceiling; the requester cannot decide their own request; and none
// of it changes the request or exec2's permissions.
func TestAttack_Requests_ApprovalIsTheCeilingOfTheApprover(t *testing.T) {
	t.Parallel()
	w := hosttest.NewAttackWorld(t)
	p := permission.IdentityPermissions
	notHeld := w.SubmitFor(t, "exec2", p.Inventory.Catalog.Manage) // the Team Lead does not hold it
	mustHold := w.SubmitFor(t, "exec2", p.Users.UpdatePermissions) // an Administrator must HOLD it to approve it
	decide := func(verb, id string) (string, any) {
		path := "/api/v1/permission-requests/" + id + "/" + verb
		if verb == "deny" {
			return path, ports.DenyPermissionRequestRequest{DecisionReason: "attack"}
		}
		return path, ports.ApprovePermissionRequestRequest{DecisionReason: "attack"}
	}
	var rows []hosttest.Attack
	for _, verb := range []string{"approve", "deny"} {
		path, body := decide(verb, notHeld)
		for _, who := range []string{"exec", "norole", "custom", "sales", "hr", "senior", "exec2"} {
			status, code := http.StatusNotFound, "permission_request_not_found"
			if who == "exec2" {
				status, code = http.StatusForbidden, "self_modification_forbidden"
			}
			rows = append(rows, hosttest.Attack{Who: who, What: verb + " a request they may not decide", Method: http.MethodPost, Path: path, Body: body, Status: status, Code: code})
		}
		// the victim tenant's owner cannot even see it
		rows = append(rows, hosttest.Attack{Tok: w.Victim.AccessToken, Who: "victim-owner", What: verb + " across tenants", Method: http.MethodPost, Path: path, Body: body,
			Status: http.StatusNotFound, Code: "permission_request_not_found"})
	}
	// the requester's manager decides within her own authority: she does not hold the name.
	path, body := decide("approve", notHeld)
	rows = append(rows, hosttest.Attack{Who: "lead", What: "approve a name she does not hold", Method: http.MethodPost, Path: path, Body: body,
		Status: http.StatusForbidden, Code: "grant_exceeds_authority"})
	// an Administrator without tenant.admin does not hold roles.manage (must-hold set).
	path, body = decide("approve", mustHold)
	rows = append(rows, hosttest.Attack{Who: "adminRO", What: "approve a must-hold name without holding it", Method: http.MethodPost, Path: path, Body: body,
		Status: http.StatusForbidden, Code: "grant_exceeds_authority"})
	w.AssertGrouped(t, rows)
}
