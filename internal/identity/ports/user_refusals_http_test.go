package ports_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/slug"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login/logintest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership/membershiptest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa/mfatest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person/persontest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken/refreshtokentest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role/roletest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant/tenanttest"
	"github.com/leadkart/leadkart-go/internal/identity/integrationevents"
)

type noMfaEvents struct{}

func (noMfaEvents) EnqueueInTx(context.Context, ...integrationevents.Event) error { return nil }

type cleanPasswords struct{}

func (cleanPasswords) IsBreached(context.Context, string) (bool, error) { return false, nil }

func acmeTenants(t *testing.T) *tenanttest.FakeRepository {
	t.Helper()
	repo := tenanttest.NewFakeRepository()
	s, err := slug.New("acme")
	if err != nil {
		t.Fatalf("slug: %v", err)
	}
	addr, err := email.New("admin@example.test")
	if err != nil {
		t.Fatalf("email: %v", err)
	}
	tn, err := tenant.New(tenancy.ID(azTenant), s, "Acme Pharma Pvt Ltd", "Acme", addr, bodyNow)
	if err != nil {
		t.Fatalf("tenant.New: %v", err)
	}
	if err := repo.Add(t.Context(), tn); err != nil {
		t.Fatalf("tenants.Add: %v", err)
	}
	return repo
}

func oneMember(t *testing.T, id string, status membership.Status) *membershiptest.FakeRepository {
	t.Helper()
	mems := membershiptest.NewFakeRepository()
	if err := mems.Add(t.Context(), membership.UnmarshalFromDB(membership.Snapshot{
		ID: memberid.ID(id), PersonID: person.ID(id), TenantID: tenancy.ID(azTenant), Status: status, JoinedAt: bodyNow,
	})); err != nil {
		t.Fatalf("mems.Add: %v", err)
	}
	return mems
}

func TestCreateUser_AFormerMemberIsAConflictWithItsOwnCode(t *testing.T) {
	t.Parallel()
	persons := persontest.NewFakeRepository()
	addr, err := email.New("former@example.test")
	if err != nil {
		t.Fatalf("email: %v", err)
	}
	p, err := person.New(person.ID(azOther), addr, "Former", "Member", bodyNow)
	if err != nil {
		t.Fatalf("person.New: %v", err)
	}
	if err := persons.Add(t.Context(), p); err != nil {
		t.Fatalf("persons.Add: %v", err)
	}
	mems := oneMember(t, azOther, membership.StatusInactive)
	var a app.Application
	a.Commands.CreateUser = command.NewCreateUserHandler(inlineUoW{}, persons, mems, acmeTenants(t), refreshtokentest.NewFakeRepository(),
		logintest.NewFakeRepository(), testNewStamp, everyAttempt{}, func() time.Time { return bodyNow },
		func() person.ID { return "0190a000-0000-7000-8000-0000000000e1" },
		func() memberid.ID { return "0190a000-0000-7000-8000-0000000000e2" }).
		WithAuthority(bodyLock{}, roletest.NewFakeRepository()).WithBreachChecker(cleanPasswords{})

	rec := azServeApp(t, a, bodyImpersonating(permission.IdentityPermissions.Users.Create), http.MethodPost, "/api/v1/users",
		`{"email":"former@example.test","password":"Str0ng-Passw0rd!x","first_name":"Former","last_name":"Member"}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "user_already_member") {
		t.Fatalf("status %d %s, want 409 user_already_member", rec.Code, rec.Body.String())
	}
}

func TestReactivateUser_TheTemporaryPasswordIsNeverCached(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	mems := oneMember(t, azOther, membership.StatusLeft)
	// The acting admin is re-read by the command, so they and the role that grants the act are stored.
	roles := roletest.NewFakeRepository()
	admin, err := role.New(role.ID(azRole), tenancy.ID(azTenant), "Admin", false, role.HierarchyLevelAdmin, false, bodyNow)
	if err != nil {
		t.Fatalf("role.New: %v", err)
	}
	for _, perm := range []string{p.Users.Reactivate, p.Users.Update} {
		if err := admin.GrantPermission(permission.FromConstant(perm), bodyNow); err != nil {
			t.Fatalf("GrantPermission: %v", err)
		}
	}
	if err := roles.Add(t.Context(), admin); err != nil {
		t.Fatalf("roles.Add: %v", err)
	}
	if err := mems.Add(t.Context(), membership.UnmarshalFromDB(membership.Snapshot{
		ID: azSelf, PersonID: azSelf, TenantID: tenancy.ID(azTenant), Status: membership.StatusActive, RoleAssignments: []role.ID{admin.ID()}, JoinedAt: bodyNow,
	})); err != nil {
		t.Fatalf("mems.Add: %v", err)
	}
	var a app.Application
	a.Commands.ReactivateUser = command.NewReactivateUserHandler(inlineUoW{}, bodyLock{}, mems, roles, bodyPersons{},
		logintest.NewFakeRepository(), testNewStamp, refreshtokentest.NewFakeRepository(), acmeTenants(t), everyAttempt{}, func() time.Time { return bodyNow })

	rec := azServeApp(t, a, bodyAdminClaims(p.Users.Reactivate, p.Users.Update), http.MethodPost, "/api/v1/users/"+azOther+"/reactivate", "")
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), "temporary_password") {
		t.Fatalf("status %d %s, want 201 with the temporary password", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control %q, want no-store", got)
	}
}

func TestPlatformMfaReset_NothingEnrolledIsAConflictWithItsOwnCode(t *testing.T) {
	t.Parallel()
	mems := membershiptest.NewFakeRepository()
	logins := logintest.NewFakeRepository()
	now := func() time.Time { return bodyNow }
	guard := command.NewPersonChangeGuard(inlineUoW{}, bodyLock{}, mems, roletest.NewFakeRepository(), bodyPersons{}, logins, testNewStamp, now)
	var a app.Application
	a.Commands.MfaReset = command.NewMfaResetHandler(guard, mems, logins, refreshtokentest.NewFakeRepository(),
		mfatest.NewFakeRepository(), mfatest.NewFakeCodeCounts(), noMfaEvents{}, now, testNewStamp)
	operator := &jwt.Claims{
		TenantID: azTenant, TenantSlug: authn.PlatformTenantSlug, IsPlatform: true, MembershipID: azSelf, SecurityStamp: "stamp",
		FamilyID: "0190a000-0000-7000-8000-0000000000f1", Permissions: []string{permission.IdentityPermissions.Platform.UsersManage},
	}
	operator.Subject = "0190a000-0000-7000-8000-0000000000ff"

	rec := azServeApp(t, a, operator, http.MethodPost, "/api/v1/platform/persons/"+azOther+"/mfa-resets", `{"reason":"phone and codes lost"}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "mfa_not_enrolled") {
		t.Fatalf("status %d %s, want 409 mfa_not_enrolled", rec.Code, rec.Body.String())
	}
}
