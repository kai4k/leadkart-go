package ports_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login/logintest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership/membershiptest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permissionrequest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permissionrequest/permissionrequesttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role/roletest"
)

// The permission-request routes map each refusal to its own status and code.
func TestPermissionRequestRefusals_StatusAndCode(t *testing.T) {
	t.Parallel()
	now := func() time.Time { return bodyNow }
	mems := membershiptest.NewFakeRepository()
	roles := roletest.NewFakeRepository()
	seedBodyActor(t, mems, roles)
	requests := permissionrequesttest.NewFakeRepository()
	const decided = "0190a000-0000-7000-8000-00000000d001"
	old, err := permissionrequest.New(permissionrequest.ID(decided), tenancy.ID(azTenant), memberid.ID(azSelf),
		permission.FromConstant(permission.IdentityPermissions.Users.View), 7, "needed for the month-end rollout", bodyNow)
	if err != nil {
		t.Fatalf("permissionrequest.New: %v", err)
	}
	if err := old.Cancel(bodyNow); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if err := requests.Add(t.Context(), old); err != nil {
		t.Fatalf("requests.Add: %v", err)
	}

	// Two other members' requests, for the decider: one already cancelled, one whose requester is switched off.
	const othersDecided, fromSwitchedOff = "0190a000-0000-7000-8000-00000000d002", "0190a000-0000-7000-8000-00000000d003"
	for _, seed := range []struct {
		request, member string
		off             bool
	}{
		{othersDecided, "0190a000-0000-7000-8000-00000000a002", false},
		{fromSwitchedOff, "0190a000-0000-7000-8000-00000000a003", true},
	} {
		other, err := membership.New(memberid.ID(seed.member), person.ID(seed.member), tenancy.ID(azTenant), "", bodyNow)
		if err != nil {
			t.Fatalf("membership.New: %v", err)
		}
		req, err := permissionrequest.New(permissionrequest.ID(seed.request), tenancy.ID(azTenant), other.ID(),
			permission.FromConstant(permission.IdentityPermissions.Users.View), 7, "needed for the month-end rollout", bodyNow)
		if err != nil {
			t.Fatalf("permissionrequest.New: %v", err)
		}
		if seed.off {
			err = other.SwitchOff("on leave", bodyNow)
		} else {
			err = req.Cancel(bodyNow)
		}
		if err != nil {
			t.Fatalf("seed %s: %v", seed.request, err)
		}
		if err := mems.Add(t.Context(), other); err != nil {
			t.Fatalf("mems.Add: %v", err)
		}
		if err := requests.Add(t.Context(), req); err != nil {
			t.Fatalf("requests.Add: %v", err)
		}
	}

	var a app.Application
	a.Commands.RequestPermissionElevation = command.NewRequestPermissionElevationHandler(inlineUoW{}, bodyLock{}, requests, mems, now,
		func() permissionrequest.ID { return permissionrequest.ID(uuid.Must(uuid.NewV7()).String()) })
	a.Commands.CancelPermissionRequest = command.NewCancelPermissionRequestHandler(inlineUoW{}, bodyLock{}, requests, now)
	a.Commands.DenyPermissionRequest = command.NewDenyPermissionRequestHandler(inlineUoW{}, bodyLock{}, requests, mems, roles, bodyPersons{}, now)
	a.Commands.ApprovePermissionRequest = command.NewApprovePermissionRequestHandler(inlineUoW{}, bodyLock{}, requests, mems, roles,
		bodyPersons{}, logintest.NewFakeRepository(), testNewStamp, now, uuid.New)

	perms := permission.IdentityPermissions
	claims := azClaims(perms.Meta.RequestPermissionElevation)
	decider := bodyAdminClaims(perms.Users.View, perms.Roles.Approve)
	const base = "/api/v1/permission-requests"
	const missing = base + "/0190a000-0000-7000-8000-00000000dead"
	submit := func(perm string) string {
		return `{"permission":"` + perm + `","reason":"needed for the month-end rollout"}`
	}
	ask := submit(perms.Tasks.WorkItems.Reassign)
	if rec := azServeApp(t, a, claims, "POST", base, ask); rec.Code != http.StatusCreated {
		t.Fatalf("submit: %d %s, want 201", rec.Code, rec.Body.String())
	}

	for _, tc := range []struct {
		name, path, body string
		status           int
		code             string
	}{
		{"a second pending ask", base, ask, http.StatusConflict, "permission_request_pending_exists"},
		{"a permission no one may ask for", base, submit(perms.Meta.TenantAdmin), http.StatusUnprocessableEntity, "permission_not_requestable"},
		{"cancel unknown", missing + "/cancel", "", http.StatusNotFound, "permission_request_not_found"},
		{"cancel decided", base + "/" + decided + "/cancel", "", http.StatusConflict, "permission_request_not_pending"},
		{"approve unknown", missing + "/approve", "", http.StatusNotFound, "permission_request_not_found"},
		{"deny unknown", missing + "/deny", `{"decision_reason":"not this quarter"}`, http.StatusNotFound, "permission_request_not_found"},
		{"approve decided", base + "/" + othersDecided + "/approve", "", http.StatusConflict, "permission_request_not_pending"},
		{"deny decided", base + "/" + othersDecided + "/deny", `{"decision_reason":"not this quarter"}`, http.StatusConflict, "permission_request_not_pending"},
		{"approve for a switched-off requester", base + "/" + fromSwitchedOff + "/approve", "", http.StatusConflict, "permission_request_requester_inactive"},
	} {
		caller := claims
		if tc.status == http.StatusConflict && tc.path != base && !strings.Contains(tc.path, decided) {
			caller = decider
		}
		rec := azServeApp(t, a, caller, "POST", tc.path, tc.body)
		var got struct {
			Error string `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != tc.status || got.Error != tc.code {
			t.Errorf("%s: %d %s, want %d %s", tc.name, rec.Code, rec.Body.String(), tc.status, tc.code)
		}
	}
}
