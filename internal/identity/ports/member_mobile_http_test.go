package ports_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership/membershiptest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role/roletest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

const (
	mobileHeld  = "+919829012345"
	mobileSelf  = "+919829099999"
	mobileOther = "0190a000-0000-7000-8000-0000000000b1"
)

// mobileApp is a company of three: the caller (azSelf, an Administrator-tier role), azOther with no
// mobile, and mobileOther holding mobileHeld; with the profile write and the user reads.
func mobileApp(t *testing.T) app.Application {
	t.Helper()
	mems := membershiptest.NewFakeRepository()
	roles := roletest.NewFakeRepository()
	adm, err := role.New(role.ID(azRole), tenant.ID(azTenant), "Admin", false, role.HierarchyLevelAdmin, false, bodyNow)
	if err != nil {
		t.Fatalf("role.New: %v", err)
	}
	if err := roles.Add(t.Context(), adm); err != nil {
		t.Fatalf("roles.Add: %v", err)
	}
	for _, s := range []membership.Snapshot{
		{ID: azSelf, RoleAssignments: []role.ID{adm.ID()}, Mobile: mobileSelf},
		{ID: azOther},
		{ID: mobileOther, Mobile: mobileHeld},
	} {
		s.PersonID, s.TenantID, s.Status, s.JoinedAt = person.ID(s.ID), tenant.ID(azTenant), membership.StatusActive, bodyNow
		if err := mems.Add(t.Context(), membership.UnmarshalFromDB(s)); err != nil {
			t.Fatalf("mems.Add: %v", err)
		}
	}
	a := statusListApp(t, mems, &handoverProbe{})
	a.Commands.UpdateUserProfile = command.NewUpdateUserProfileHandler(inlineUoW{}, bodyLock{}, mems, roles, bodyPersons{}, func() time.Time { return bodyNow })
	return a
}

func profileBody(mobile string) string {
	b, _ := json.Marshal(map[string]string{"designation": "Rep", "department": "", "status_message": "", "mobile": mobile}) // arch-test:ignore-err - fixed shape
	return string(b)
}

// Lane OW: a bad mobile is 422 validation_failed under `mobile`; a number another current member
// holds is 409 mobile_taken under `mobile`; both are codes, never the number.
func TestUpdateUserProfile_MobileRefusals(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	for _, tc := range []struct {
		name, mobile, code string
		status             int
	}{
		{"not a mobile", "12345", ports.ErrCodeValidationFailed, http.StatusUnprocessableEntity},
		{"another member's", "98290 12345", ports.ErrCodeMobileTaken, http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := azServeApp(t, mobileApp(t), bodyAdminClaims(p.Users.Update, p.Users.View), http.MethodPatch, "/api/v1/users/"+azOther+"/profile", profileBody(tc.mobile))
			if rec.Code != tc.status {
				t.Fatalf("status %d %s, want %d", rec.Code, rec.Body.String(), tc.status)
			}
			var er ports.ErrorResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &er); err != nil {
				t.Fatalf("decode: %v", err)
			}
			want := map[string]string{ports.ErrCodeValidationFailed: ports.FieldCodeInvalidPhone, ports.ErrCodeMobileTaken: ports.ErrCodeMobileTaken}[tc.code]
			if er.Error != tc.code || len(er.Errors) != 1 || len(er.Errors["mobile"]) != 1 || er.Errors["mobile"][0] != want {
				t.Fatalf("problem = %+v, want %s with errors{mobile:[%s]}", er, tc.code, want)
			}
		})
	}
}

// The mobile is read by whoever may manage the team (identity.users.update) and by the member; a
// caller who may only view the team never sees it, on the detail or the list.
func TestUserReads_MobileOnlyForTeamManagers(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	read := func(t *testing.T, perms []string, path string) []byte {
		t.Helper()
		rec := azServeApp(t, mobileApp(t), azClaims(perms...), http.MethodGet, path, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", path, rec.Code, rec.Body.String())
		}
		return rec.Body.Bytes()
	}
	mobileOf := func(t *testing.T, body []byte) string {
		t.Helper()
		var u ports.UserDto
		if err := json.Unmarshal(body, &u); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return u.Mobile
	}
	listed := func(t *testing.T, body []byte) string {
		t.Helper()
		var l ports.ListUsersResponse
		if err := json.Unmarshal(body, &l); err != nil {
			t.Fatalf("decode: %v", err)
		}
		for _, u := range l.Users {
			if u.MembershipID == mobileOther {
				return u.Mobile
			}
		}
		t.Fatalf("member %s not listed: %s", mobileOther, body)
		return ""
	}
	if got := mobileOf(t, read(t, []string{p.Users.View, p.Users.Update}, "/api/v1/users/"+mobileOther)); got != mobileHeld {
		t.Errorf("detail for a team manager: mobile %q, want %s", got, mobileHeld)
	}
	if got := listed(t, read(t, []string{p.Users.View, p.Users.Update}, "/api/v1/users")); got != mobileHeld {
		t.Errorf("list for a team manager: mobile %q, want %s", got, mobileHeld)
	}
	if got := mobileOf(t, read(t, []string{p.Users.View}, "/api/v1/users/"+mobileOther)); got != "" {
		t.Errorf("detail for a viewer: mobile %q, want none", got)
	}
	if got := listed(t, read(t, []string{p.Users.View}, "/api/v1/users")); got != "" {
		t.Errorf("list for a viewer: mobile %q, want none", got)
	}
	if got := mobileOf(t, read(t, nil, "/api/v1/users/"+azSelf)); got != mobileSelf {
		t.Errorf("the member's own: mobile %q, want %s", got, mobileSelf)
	}
}
