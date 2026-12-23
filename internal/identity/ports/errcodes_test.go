package ports_test

import (
	"encoding/json"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership/membershiptest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role/roletest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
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
	adm, err := role.New(role.ID(azRole), tenancy.ID(azTenant), "Admin", false, role.HierarchyLevelAdmin, false, bodyNow)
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
		s.PersonID, s.TenantID, s.Status, s.JoinedAt = person.ID(s.ID), tenancy.ID(azTenant), membership.StatusActive, bodyNow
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

// readUser is GET /users/{id} decoded, plus the raw keys so a test can tell an
// absent field from an empty one.
func readUser(t *testing.T, rec *httptest.ResponseRecorder) (ports.UserDto, map[string]json.RawMessage) {
	t.Helper()
	body := rec.Body.Bytes()
	if rec.Code != http.StatusOK {
		t.Fatalf("GET user: %d %s", rec.Code, body)
	}
	var dto ports.UserDto
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(body, &dto); err != nil {
		t.Fatalf("decode user: %v", err)
	}
	if err := json.Unmarshal(body, &keys); err != nil {
		t.Fatalf("decode keys: %v", err)
	}
	return dto, keys
}

// The single-user read hands the overrides' version to exactly the callers it
// hands the overrides to; the save applies only with the version of the live
// state, and every save changes it.
func TestUserPermissionOverrides_TheSaveNeedsTheVersionOfTheRead(t *testing.T) {
	t.Parallel()
	pm := permission.IdentityPermissions
	a := selfTargetApp(t)
	admin := bodyAdminClaims(pm.Meta.TenantAdmin)
	userPath := "/api/v1/users/" + azOther
	get := func() (ports.UserDto, map[string]json.RawMessage) {
		rec := azServeApp(t, a, admin, "GET", userPath, "")
		return readUser(t, rec)
	}
	save := func(version string) (int, ports.ErrorResponse) {
		body, err := json.Marshal(ports.ReplaceUserPermissionOverridesRequest{Granted: []string{pm.Tasks.WorkItems.Reassign}, Revoked: []string{}, OverridesVersion: version})
		if err != nil {
			t.Fatalf("encode: %v", err)
		}
		rec := azServeApp(t, a, admin, "PATCH", userPath+"/permission-overrides", string(body))
		var er ports.ErrorResponse
		if rec.Code >= http.StatusBadRequest && rec.Body.Len() > 0 { // a 200 body is the user, not an error
			if err := json.Unmarshal(rec.Body.Bytes(), &er); err != nil {
				t.Fatalf("decode %s: %v", rec.Body.String(), err)
			}
		}
		return rec.Code, er
	}

	before, keys := get()
	if before.PermissionOverrides == nil || before.OverridesVersion == "" {
		t.Fatalf("the read gave overrides %+v and version %q to a caller who may change them, want both (keys %v)", before.PermissionOverrides, before.OverridesVersion, keys)
	}
	if code, er := save("ov1-not-the-version-of-anything"); code != http.StatusConflict || er.Error != ports.ErrCodeOverridesChanged {
		t.Fatalf("a save with another state's version: %d %q, want 409 %s", code, er.Error, ports.ErrCodeOverridesChanged)
	}
	if now, _ := get(); now.OverridesVersion != before.OverridesVersion || len(now.PermissionOverrides.Granted) != 0 {
		t.Fatalf("the refused save changed the overrides: %+v (version %q, was %q)", now.PermissionOverrides, now.OverridesVersion, before.OverridesVersion)
	}
	if code, er := save(before.OverridesVersion); code != http.StatusOK {
		t.Fatalf("a save with the version of the read: %d %q, want 200", code, er.Error)
	}
	after, _ := get()
	if after.OverridesVersion == "" || after.OverridesVersion == before.OverridesVersion {
		t.Fatalf("the version after a save is %q (was %q), want a new one", after.OverridesVersion, before.OverridesVersion)
	}
	// the same form saved twice: its version is now the previous state's
	if code, er := save(before.OverridesVersion); code != http.StatusConflict || er.Error != ports.ErrCodeOverridesChanged {
		t.Fatalf("the same form saved a second time: %d %q, want 409 %s", code, er.Error, ports.ErrCodeOverridesChanged)
	}
}

// A caller who is not shown the overrides is not shown their version either.
func TestUserPermissionOverrides_TheVersionIsAbsentWithTheOverrides(t *testing.T) {
	t.Parallel()
	pm := permission.IdentityPermissions
	a := selfTargetApp(t)
	for name, tc := range map[string]struct {
		path   string
		claims []string
	}{
		"a caller without the permission that changes them": {"/api/v1/users/" + azOther, []string{pm.Users.View}},
		"a caller reading themself":                         {"/api/v1/users/" + azSelf, []string{pm.Meta.TenantAdmin}},
	} {
		rec := azServeApp(t, a, bodyAdminClaims(tc.claims...), "GET", tc.path, "")
		_, keys := readUser(t, rec)
		for _, k := range []string{"permission_overrides", "overrides_version"} {
			if _, present := keys[k]; present {
				t.Errorf("%s: the read carries %s (%s)", name, k, rec.Body.String())
			}
		}
	}
}

// overrides_version is a required field of the save: absent, null or empty it
// is a 400 naming the field, and nothing is decided.
func TestUserPermissionOverrides_TheVersionIsRequired(t *testing.T) {
	t.Parallel()
	pm := permission.IdentityPermissions
	a := selfTargetApp(t)
	for name, body := range map[string]string{
		"absent": `{"granted":[],"revoked":[]}`,
		"null":   `{"granted":[],"revoked":[],"overrides_version":null}`,
		"empty":  `{"granted":[],"revoked":[],"overrides_version":""}`,
		"blank":  `{"granted":[],"revoked":[],"overrides_version":"  "}`,
	} {
		rec := azServeApp(t, a, bodyAdminClaims(pm.Meta.TenantAdmin), "PATCH", "/api/v1/users/"+azOther+"/permission-overrides", body)
		var er ports.ErrorResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &er); err != nil {
			t.Fatalf("%s: decode %s: %v", name, rec.Body.String(), err)
		}
		if rec.Code != http.StatusBadRequest || er.Error != ports.ErrCodeInvalidBody {
			t.Errorf("%s: %d %q, want 400 %s", name, rec.Code, er.Error, ports.ErrCodeInvalidBody)
		}
		if got := er.Errors["overrides_version"]; len(got) != 1 || got[0] != "required" {
			t.Errorf("%s: errors[overrides_version] = %v, want [required]", name, got)
		}
	}
}
