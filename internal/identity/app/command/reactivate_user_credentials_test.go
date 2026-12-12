package command_test

import (
	"errors"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login/logintest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/passwordpolicy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person/persontest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/signin"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant/tenanttest"
)

// Re-review 2 RR2-C1: reactivation gives a person back a company, and accounts are
// admin-managed, so the reactivating admin issues a fresh temporary password, exactly like a
// reset: whatever the person last held (a password another company's admin chose at a forced
// change, a temporary one that admin knows) never signs in again.

func (w *credWorld) reactivator() command.ReactivateUserHandler {
	return w.reactivatorWithin(unlimitedAttempts{})
}

// reactivatorWithin is the reactivation on the budget attempts.
func (w *credWorld) reactivatorWithin(attempts command.AttemptLimiter) command.ReactivateUserHandler {
	return command.NewReactivateUserHandler(fakeUoW{}, w.lock, w.members, w.roles, w.personsRepo(), w.logins, w.families, tenanttest.NewFakeRepository(), attempts, awClock)
}

// unlimitedAttempts is the budget of a test that is not about the budget: every attempt allowed.
type unlimitedAttempts struct{}

func (unlimitedAttempts) Allow(string) (bool, time.Duration) { return true, 0 }

// inactiveExec is a Sales Executive who left, whose login in the company holds a password of
// their own (memberPassword).
func (w *credWorld) inactiveExec(t *testing.T) *membership.Membership {
	t.Helper()
	m := w.memberSnap(t, membership.Snapshot{RoleAssignments: roleIDs([]*role.Role{w.exec}), Status: membership.StatusLeft})
	personFor(t, w.persons, m.PersonID())
	w.withPassword(t, m)
	return m
}

func TestReactivateUser_IssuesAFreshTemporaryPassword(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	admin := w.member(t, w.admin)
	personFor(t, w.persons, admin.PersonID())
	exec := w.inactiveExec(t)
	fam := seedFamilyIn(t, w.families, exec.PersonID(), awTenant)

	res, err := w.reactivator().WithTemporaryPasswordTTL(2*time.Hour).Handle(t.Context(), command.ReactivateUserCommand{
		TenantID: awTenant, MembershipID: exec.ID(), Actor: w.adminOf(t, admin)})
	if err != nil {
		t.Fatal(err)
	}
	temp := res.TemporaryPassword
	if len(temp) < 16 || !strings.ContainsFunc(temp, unicode.IsUpper) || !strings.ContainsFunc(temp, unicode.IsLower) ||
		!strings.ContainsFunc(temp, unicode.IsDigit) || strings.ContainsAny(temp, "0O1lI*_`~") {
		t.Fatalf("temporary password %q does not meet the rules", temp)
	}
	if m, _ := w.members.GetByID(t.Context(), awTenant, exec.ID()); m.Status() != membership.StatusActive {
		t.Fatalf("status %s, want active", m.Status())
	}
	if w.signsIn(t, exec.ID(), memberPassword) {
		t.Fatal("the member's own password still signs in after the reactivation")
	}
	wantInitialPassword(t, w.logins, exec.ID(), temp, 2*time.Hour, w.families, fam, admin.PersonID())
}

// ADR 0079 amendment (supersedes pre-flight F7 and owner decision 2026-12-08 C1(a)): a person who
// signs in to another company, Active or switched off there, comes back with a fresh temporary
// password on this company's login; their login and session in the other company are untouched.
func TestReactivate_PersonKnownElsewhereGetsThisCompanysTemporaryPassword(t *testing.T) {
	t.Parallel()
	for _, status := range []membership.Status{membership.StatusActive, membership.StatusInactive} {
		t.Run(status.String(), func(t *testing.T) {
			t.Parallel()
			w := newCredWorld(t)
			admin := w.member(t, w.admin)
			personFor(t, w.persons, admin.PersonID())
			exec := w.inactiveExec(t)
			inY := w.elsewhere(t, exec, status)
			seedPassword(t, w.logins, inY, "Y-Own-Passw0rd")
			yBefore := w.loginOf(t, inY.ID())
			yFamily := seedFamilyIn(t, w.families, exec.PersonID(), inY.TenantID())

			res, err := w.reactivator().Handle(t.Context(), command.ReactivateUserCommand{TenantID: awTenant, MembershipID: exec.ID(), Actor: w.adminOf(t, admin)})
			if err != nil {
				t.Fatalf("reactivate: %v", err)
			}
			if res.TemporaryPassword == "" || !w.signsIn(t, exec.ID(), res.TemporaryPassword) {
				t.Fatalf("answer %+v, want this company's temporary password on its login", res)
			}
			if w.loginOf(t, inY.ID()) != yBefore {
				t.Fatal("the reactivation changed the login of the other company")
			}
			if f, _ := w.families.GetByID(t.Context(), yFamily); f == nil || f.IsRevoked() {
				t.Fatal("the reactivation ended the session of the other company")
			}
		})
	}
}

// Reactivation is decided like a reset (the Administrator tier, strictly above, never self, never
// an owner, never an impersonation session), before an attempt is spent or a password hashed: the
// gate is saturated and the budget records every key, so a refusal that reached either would
// answer ErrBusy or leave a key. An active member is not reactivated (no password is issued).
func TestReactivateUser_Refusals(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	owner := w.memberSnap(t, membership.Snapshot{RoleAssignments: roleIDs([]*role.Role{w.owner}), Status: membership.StatusLeft})
	admin := w.member(t, w.admin)
	peer := w.memberSnap(t, membership.Snapshot{RoleAssignments: roleIDs([]*role.Role{w.admin}), Status: membership.StatusLeft})
	hr := w.member(t, w.hr)
	active := w.member(t, w.exec)
	user := w.member(t, w.exec)
	exec := w.inactiveExec(t)
	for _, m := range []*membership.Membership{owner, admin, peer, hr, active, user} {
		personFor(t, w.persons, m.PersonID())
	}
	adminActor := w.adminOf(t, admin)
	r := authority.RankOwner.Int()
	impersonating, err := authority.NewActor(authority.ActorInput{MembershipID: admin.ID(), TenantID: awTenant, Rank: &r,
		EffectivePermissions: tenantAdminEffective(), IsImpersonation: true})
	if err != nil {
		t.Fatal(err)
	}
	p := permission.IdentityPermissions
	limiter := &budget{allow: 100}
	h := w.reactivatorWithin(limiter).WithArgonGate(saturatedGate(t))
	reactivate := func(m membership.ID, a authority.Actor) error {
		_, err := h.Handle(t.Context(), command.ReactivateUserCommand{TenantID: awTenant, MembershipID: m, Actor: a})
		return err
	}
	cases := []struct {
		name string
		err  error
		want error
	}{
		{"an owner: staff only", reactivate(owner.ID(), adminActor), authority.ErrCredentialsStaffOnly},
		{"a peer admin: lateral", reactivate(peer.ID(), adminActor), authority.ErrInsufficientRank},
		{"an HR Manager holding users.update and users.reactivate",
			reactivate(exec.ID(), credActor(t, hr, authority.RankManager, p.Users.Update, p.Users.Reactivate)), authority.ErrAdminTierOnly},
		{"without users.update", reactivate(exec.ID(), credActor(t, user, authority.RankAdmin, p.Users.Reactivate)), authority.ErrNoAuthority},
		{"an impersonation session", reactivate(exec.ID(), impersonating), authority.ErrImpersonationNotAllowed},
		{"an active member", reactivate(active.ID(), adminActor), command.ErrMemberAlreadyActive},
		{"no such member", reactivate(membership.ID(awID(4444)), adminActor), command.ErrUserNotFound},
	}
	for _, c := range cases {
		if !errors.Is(c.err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, c.err, c.want)
		}
	}
	if len(limiter.keys) != 0 {
		t.Errorf("refused reactivations spent %d attempts", len(limiter.keys))
	}
	for _, m := range []*membership.Membership{owner, peer, exec} {
		if got, _ := w.members.GetByID(t.Context(), awTenant, m.ID()); got.Status() != membership.StatusLeft {
			t.Errorf("a refused reactivation reactivated %s", m.ID())
		}
		if w.loginOf(t, m.ID()).mustChange {
			t.Errorf("a refused reactivation changed the password of %s", m.ID())
		}
	}
}

// A reactivation spends the acting person's reset budget (it issues the same temporary password):
// over it, nothing is reactivated.
func TestReactivateUser_SpendsTheResetBudget(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	admin := w.member(t, w.admin)
	personFor(t, w.persons, admin.PersonID())
	exec := w.inactiveExec(t)
	_, err := w.reactivatorWithin(&budget{allow: 0}).Handle(t.Context(), command.ReactivateUserCommand{
		TenantID: awTenant, MembershipID: exec.ID(), Actor: w.adminOf(t, admin)})
	var tooMany *signin.TooManyAttemptsError
	if !errors.As(err, &tooMany) {
		t.Fatalf("over the budget: %v, want signin.TooManyAttemptsError", err)
	}
	if got, _ := w.members.GetByID(t.Context(), awTenant, exec.ID()); got.Status() != membership.StatusLeft {
		t.Fatal("reactivated over the budget")
	}
}

// LeadKart staff reactivate through an operator scope with platform.users.manage; a member of
// the platform tenant (LeadKart staff themself) only a super user reactivates, never a plain
// operator, and never the operator's own person.
func TestReactivateUser_StaffReactivation(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	exec := w.inactiveExec(t)
	if _, err := w.reactivator().Handle(t.Context(), command.ReactivateUserCommand{TenantID: awTenant, MembershipID: exec.ID(),
		Actor: staffActor(t, false, person.ID(awID(9002)))}); err != nil {
		t.Fatalf("operator scope reactivation: %v", err)
	}
	if !w.loginOf(t, exec.ID()).mustChange {
		t.Fatal("the operator's reactivation issued no temporary password")
	}

	// awTenant as LeadKart's own tenant: its members are staff, the acting one among them (a
	// member acting in their own tenant is read again under the lock).
	staffMember := w.inactiveExec(t)
	superRole := w.addRoleSnap(t, role.Snapshot{ID: role.ID(awID(61)), TenantID: awTenant, Name: "Super Admin", IsSystemDefault: true, IsSuperAdmin: true,
		HierarchyLevel: role.HierarchyLevelOwner, CreatedAt: testNow, IsActive: true})
	acting := w.member(t, superRole)
	personFor(t, w.persons, acting.PersonID())
	inPlatform := func(super bool, who person.ID) authority.Actor {
		r := authority.RankAdmin.Int()
		a, err := authority.NewActor(authority.ActorInput{MembershipID: acting.ID(), TenantID: awTenant, PlatformTenantID: awTenant, Rank: &r,
			IsPlatformOperator: !super, IsSuperUser: super, OperatorPersonID: who,
			EffectivePermissions: append(tenantAdminEffective(), permission.IdentityPermissions.Platform.UsersManage)})
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	h := w.reactivator()
	if _, err := h.Handle(t.Context(), command.ReactivateUserCommand{TenantID: awTenant, MembershipID: staffMember.ID(),
		Actor: inPlatform(false, person.ID(awID(9102)))}); !errors.Is(err, authority.ErrInsufficientRank) {
		t.Fatalf("an operator reactivating a staff member: %v, want ErrInsufficientRank", err)
	}
	if _, err := h.Handle(t.Context(), command.ReactivateUserCommand{TenantID: awTenant, MembershipID: staffMember.ID(),
		Actor: inPlatform(true, staffMember.PersonID())}); !errors.Is(err, authority.ErrSelfTarget) {
		t.Fatalf("a super user reactivating their own person: %v, want ErrSelfTarget", err)
	}
	if _, err := h.Handle(t.Context(), command.ReactivateUserCommand{TenantID: awTenant, MembershipID: staffMember.ID(),
		Actor: inPlatform(true, person.ID(awID(9103)))}); err != nil {
		t.Fatalf("a super user reactivating a staff member: %v", err)
	}
}

// The handler cannot be built without what the temporary password needs.
// Re-review 3 N5: the budget is a constructor dependency too: a reactivation without one would be
// an unbudgeted temporary-password mint, so it is never built.
func TestNewReactivateUserHandler_RequiresFamiliesTenantsAndTheBudget(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	for name, build := range map[string]func(){
		"families": func() {
			_ = command.NewReactivateUserHandler(fakeUoW{}, w.lock, w.members, w.roles, w.personsRepo(), logintest.NewFakeRepository(), nil, tenanttest.NewFakeRepository(), unlimitedAttempts{}, awClock) // arch-test:ignore-err - constructor panics, return unused
		},
		"tenants": func() {
			_ = command.NewReactivateUserHandler(fakeUoW{}, w.lock, w.members, w.roles, w.personsRepo(), logintest.NewFakeRepository(), w.families, nil, unlimitedAttempts{}, awClock) // arch-test:ignore-err - constructor panics, return unused
		},
		"the budget": func() {
			_ = command.NewReactivateUserHandler(fakeUoW{}, w.lock, w.members, w.roles, w.personsRepo(), logintest.NewFakeRepository(), w.families, tenanttest.NewFakeRepository(), nil, awClock) // arch-test:ignore-err - constructor panics, return unused
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				if recover() == nil {
					t.Errorf("built without %s", name)
				}
			}()
			build()
		})
	}
}

// Re-review 4 R4: the attempt budget is a required constructor argument of the staff reset, the
// two email edits and the caller's email-change request, as of the reactivation: a handler with
// none would be an unbudgeted temporary-password mint or an unlimited email_taken oracle, so it
// is never built (a start-up panic, not a 429 that silently never comes).
func TestAttemptBudgetedHandlers_AreNeverBuiltWithoutTheirBudget(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	for name, build := range map[string]func(){
		"PlatformResetPassword": func() {
			_ = command.NewPlatformResetPasswordHandler(w.guard, w.members, w.personsRepo(), logintest.NewFakeRepository(), w.families, tenanttest.NewFakeRepository(), nil, awClock) // arch-test:ignore-err - constructor panics, return unused
		},
		"ChangeUserEmail": func() {
			_ = command.NewChangeUserEmailHandler(w.guard, w.members, w.personsRepo(), logintest.NewFakeRepository(), w.families, w.requestsRepo(), nil, awClock, newTestPersonID) // arch-test:ignore-err - constructor panics, return unused
		},
		"ChangePersonEmail": func() {
			_ = command.NewChangePersonEmailHandler(w.guard, w.members, w.personsRepo(), logintest.NewFakeRepository(), w.families, w.requestsRepo(), nil, awClock) // arch-test:ignore-err - constructor panics, return unused
		},
		"CreateEmailChangeRequest": func() {
			_ = w.workflow().NewCreate(nil) // arch-test:ignore-err - constructor panics, return unused
		},
		"AdminResetPassword": func() {
			_ = command.NewAdminResetPasswordHandler(w.guard, w.personsRepo(), logintest.NewFakeRepository(), w.families, tenanttest.NewFakeRepository(), nil, awClock) // arch-test:ignore-err - constructor panics, return unused
		},
		"ChangePassword": func() {
			_ = command.NewChangePasswordHandler(persontest.NewFakeRepository(), logintest.NewFakeRepository(), w.families, tenanttest.NewFakeRepository(), fakeUoW{}, passwordpolicy.Noop{}, nil, awClock) // arch-test:ignore-err - constructor panics, return unused
		},
		"Refresh": func() {
			_ = command.NewRefreshHandler(nil, nil, logintest.NewFakeRepository(), nil, nil, nil, nil, nil, awClock, time.Hour, time.Hour, time.Second, refreshTestSuccessorKey) // arch-test:ignore-err - constructor panics, return unused
		},
		"CreateUser": func() {
			_ = command.NewCreateUserHandler(fakeUoW{}, w.personsRepo(), w.members, tenanttest.NewFakeRepository(), w.families, logintest.NewFakeRepository(), nil, awClock, testNewPersonID, testNewMembershipID) // arch-test:ignore-err - constructor panics, return unused
		},
		"AssignUserRole (the rerouter)": func() {
			_ = command.NewAssignUserRoleHandler(fakeUoW{}, w.lock, w.members, w.roles, w.personsRepo(), logintest.NewFakeRepository(), command.EmailChangeRerouter{}, awClock) // arch-test:ignore-err - constructor panics, return unused
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				if recover() == nil {
					t.Errorf("%s built without its attempt budget", name)
				}
			}()
			build()
		})
	}
}
