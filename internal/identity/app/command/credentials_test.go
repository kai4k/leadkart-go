package command_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/app/argon2"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/app/signin"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/emailchange"
	"github.com/leadkart/leadkart-go/internal/identity/domain/emailchange/emailchangetest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership/membershiptest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person/persontest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken/refreshtokentest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant/tenanttest"
)

// credWorld is the ADR 0078 fixture: the authority world, real person and family fakes,
// and every member's person seeded. Every person and request row write is recorded in
// order (writes), so the lock order is observable.
type credWorld struct {
	*authzWorld
	persons  *persontest.FakeRepository
	families *refreshtokentest.FakeRepository
	requests *emailchangetest.FakeRepository
	writes   *[]string
	guard    command.PersonChangeGuard
	// hr holds identity.users.update below the Administrator tier (an HR Manager).
	hr *role.Role
}

// orderedPersons records each person row write.
type orderedPersons struct {
	*persontest.FakeRepository
	writes *[]string
}

func (o orderedPersons) UpdateByID(ctx context.Context, id person.ID, fn func(*person.Person) (bool, error)) error {
	*o.writes = append(*o.writes, "person")
	return o.FakeRepository.UpdateByID(ctx, id, fn)
}

// orderedRequests records each request row write.
type orderedRequests struct {
	*emailchangetest.FakeRepository
	writes *[]string
}

func (o orderedRequests) UpdateByID(ctx context.Context, tenantID tenant.ID, id emailchange.ID, fn func(*emailchange.Request) (bool, error)) error {
	*o.writes = append(*o.writes, "request")
	return o.FakeRepository.UpdateByID(ctx, tenantID, id, fn)
}

func newCredWorld(t *testing.T) *credWorld {
	t.Helper()
	w := &credWorld{authzWorld: newAuthzWorld(t), persons: persontest.NewFakeRepository(),
		families: refreshtokentest.NewFakeRepository(), requests: emailchangetest.NewFakeRepository(), writes: &[]string{}}
	p := permission.IdentityPermissions
	w.hr = w.customRole(t, "HR Manager", role.HierarchyLevelManager, p.Users.View, p.Users.Update)
	w.guard = command.NewPersonChangeGuard(fakeUoW{}, w.lock, w.members, w.roles, w.personsRepo(), awClock)
	return w
}

func (w *credWorld) personsRepo() person.Repository {
	return orderedPersons{FakeRepository: w.persons, writes: w.writes}
}

func (w *credWorld) requestsRepo() emailchange.Repository {
	return orderedRequests{FakeRepository: w.requests, writes: w.writes}
}

// got is the stored person.
func (w *credWorld) got(t *testing.T, id person.ID) *person.Person {
	t.Helper()
	p, err := w.persons.GetByID(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// elsewhere adds m's person a membership in another company, in status s.
func (w *credWorld) elsewhere(t *testing.T, m *membership.Membership, s membership.Status) {
	t.Helper()
	w.next++
	other := membership.UnmarshalFromDB(membership.Snapshot{ID: membership.ID(awID(w.next)), PersonID: m.PersonID(),
		TenantID: tenant.ID(awID(8000)), Status: s, JoinedAt: testNow})
	if err := w.members.Add(t.Context(), other); err != nil {
		t.Fatal(err)
	}
}

// lockOut registers MaxFailedLogins wrong passwords of id.
func (w *credWorld) lockOut(t *testing.T, id person.ID) {
	t.Helper()
	err := w.persons.UpdateByID(t.Context(), id, func(p *person.Person) (bool, error) {
		for range person.MaxFailedLogins {
			p.RegisterFailedLogin(testNow)
		}
		return true, nil
	})
	if err != nil || !w.got(t, id).IsLocked(testNow) {
		t.Fatalf("lock out: %v", err)
	}
}

// budget allows the first `allow` attempts and records the keys asked.
type budget struct {
	allow int
	keys  []string
}

func (b *budget) Allow(key string) (bool, time.Duration) {
	b.keys = append(b.keys, key)
	b.allow--
	return b.allow >= 0, time.Minute
}

// credActor is the token actor of member m (its own person as the operator person).
func credActor(t *testing.T, m *membership.Membership, rank authority.Rank, perms ...string) authority.Actor {
	t.Helper()
	r := rank.Int()
	a, err := authority.NewActor(authority.ActorInput{MembershipID: m.ID(), TenantID: m.TenantID(), Rank: &r,
		EffectivePermissions: perms, OperatorPersonID: m.PersonID()})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func (w *credWorld) hrActor(t *testing.T, m *membership.Membership) authority.Actor {
	t.Helper()
	p := permission.IdentityPermissions
	return credActor(t, m, authority.RankManager, p.Users.View, p.Users.Update)
}

func staffActor(t *testing.T, super bool, who person.ID) authority.Actor {
	t.Helper()
	r := authority.RankNone.Int()
	a, err := authority.NewActor(authority.ActorInput{MembershipID: membership.ID(awID(9001)), TenantID: tenant.ID(awID(9000)), Rank: &r,
		IsPlatformOperator: !super, IsSuperUser: super, EffectivePermissions: []string{permission.IdentityPermissions.Platform.UsersManage},
		OperatorPersonID: who, PlatformTenantID: tenant.ID(awID(9000))})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func mustAddr(t *testing.T, s string) email.Address {
	t.Helper()
	a, err := email.New(s)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func (w *credWorld) resetter() command.AdminResetPasswordHandler {
	return w.resetterWithin(unlimitedAttempts{})
}

func (w *credWorld) resetterWithin(attempts command.AttemptLimiter) command.AdminResetPasswordHandler {
	return command.NewAdminResetPasswordHandler(w.guard, w.personsRepo(), w.families, tenanttest.NewFakeRepository(), attempts, awClock)
}

// The helpers below are the handlers on a budget that allows every attempt (a test that is not
// about the budget); the Within variants take the budget under test (re-review 4 R4: the budget
// is a required constructor argument).
func (w *credWorld) staffResetter() command.PlatformResetPasswordHandler {
	return w.staffResetterWithin(unlimitedAttempts{})
}

func (w *credWorld) staffResetterWithin(attempts command.AttemptLimiter) command.PlatformResetPasswordHandler {
	return command.NewPlatformResetPasswordHandler(w.guard, w.members, w.personsRepo(), w.families, tenanttest.NewFakeRepository(), attempts, awClock)
}

func (w *credWorld) emailEditor() command.ChangeUserEmailHandler {
	return w.emailEditorWithin(unlimitedAttempts{})
}

func (w *credWorld) emailEditorWithin(attempts command.AttemptLimiter) command.ChangeUserEmailHandler {
	return command.NewChangeUserEmailHandler(w.guard, w.personsRepo(), w.families, w.requestsRepo(), attempts, awClock)
}

func (w *credWorld) staffEmailEditor() command.ChangePersonEmailHandler {
	return w.staffEmailEditorWithin(unlimitedAttempts{})
}

func (w *credWorld) staffEmailEditorWithin(attempts command.AttemptLimiter) command.ChangePersonEmailHandler {
	return command.NewChangePersonEmailHandler(w.guard, w.members, w.personsRepo(), w.families, w.requestsRepo(), attempts, awClock)
}

// workflowRig is the email-change workflow with the caller's request on an unlimited budget.
type workflowRig struct {
	command.EmailChangeRequestHandlers
	Create command.CreateEmailChangeRequestHandler
}

func (w *credWorld) workflow() workflowRig {
	wf := command.NewEmailChangeRequestHandlers(w.guard, fakeUoW{}, w.lock, w.members, w.roles, w.personsRepo(), w.families, w.requestsRepo(), awClock,
		func() emailchange.ID { return emailchange.ID(ids.NewV7().String()) })
	return workflowRig{EmailChangeRequestHandlers: wf, Create: wf.NewCreate(unlimitedAttempts{})}
}

func listDecidable(t *testing.T, wf workflowRig, a authority.Actor) []*emailchange.Request {
	t.Helper()
	res, err := wf.ListDecidable.Handle(t.Context(), command.ListDecidableEmailChangeRequestsQuery{TenantID: awTenant, Actor: a, PageSize: 50})
	if err != nil {
		t.Fatal(err)
	}
	return res.Page.Items
}

func authorizeView(t *testing.T, wf workflowRig, id emailchange.ID, a authority.Actor) error {
	t.Helper()
	return wf.Authorize.Handle(t.Context(), command.AuthorizeEmailChangeRequestViewCommand{TenantID: awTenant, RequestID: id, Actor: a})
}

func (w *credWorld) adminOf(t *testing.T, m *membership.Membership) authority.Actor {
	t.Helper()
	return credActor(t, m, authority.RankAdmin, tenantAdminEffective()...)
}

func TestAdminResetPassword_ReplacesThePasswordForcesAChangeAndEndsEverySession(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	admin := w.member(t, w.admin)
	exec := w.member(t, w.exec)
	personFor(t, w.persons, admin.PersonID())
	target := personFor(t, w.persons, exec.PersonID())
	before := target.PasswordHash()
	fam := seedActiveFamily(t, w.families, exec.PersonID())

	temp, err := w.resetter().Handle(t.Context(), command.AdminResetPasswordCommand{
		TenantID: awTenant, MembershipID: exec.ID(), Actor: w.adminOf(t, admin)})
	if err != nil {
		t.Fatal(err)
	}
	if len(temp) < 16 || !strings.ContainsFunc(temp, unicode.IsUpper) || !strings.ContainsFunc(temp, unicode.IsLower) ||
		!strings.ContainsFunc(temp, unicode.IsDigit) || strings.ContainsAny(temp, "0O1lI*_`~") {
		t.Fatalf("temporary password %q does not meet the rules", temp)
	}
	got := w.got(t, exec.PersonID())
	if got.PasswordHash() == before || !got.MustChangePassword() {
		t.Fatal("the password was not replaced with a forced change")
	}
	if !got.TemporaryPasswordExpiresAt().Equal(testNow.Add(command.DefaultTemporaryPasswordTTL)) {
		t.Fatalf("temporary password expires %v, want now + %v", got.TemporaryPasswordExpiresAt(), command.DefaultTemporaryPasswordTTL)
	}
	f, _ := w.families.GetByID(t.Context(), fam)
	if revokeReasonOf(f) != "password_reset" {
		t.Fatalf("family revocation %q, want password_reset", revokeReasonOf(f))
	}
	var reset bool
	for _, e := range got.PullEvents() {
		if ev, ok := e.(person.PasswordResetByAdminEvent); ok && ev.By == admin.PersonID() {
			reset = true
		}
	}
	if !reset {
		t.Fatal("PasswordResetByAdminEvent naming the admin not recorded")
	}
}

// The temporary password lives the configured lifetime (review ACR-C2).
func TestAdminResetPassword_TemporaryPasswordLivesTheConfiguredLifetime(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	admin := w.member(t, w.admin)
	exec := w.member(t, w.exec)
	personFor(t, w.persons, admin.PersonID())
	personFor(t, w.persons, exec.PersonID())
	_, err := w.resetter().WithTemporaryPasswordTTL(2*time.Hour).Handle(t.Context(), command.AdminResetPasswordCommand{
		TenantID: awTenant, MembershipID: exec.ID(), Actor: w.adminOf(t, admin)})
	if err != nil {
		t.Fatal(err)
	}
	if got := w.got(t, exec.PersonID()).TemporaryPasswordExpiresAt(); !got.Equal(testNow.Add(2 * time.Hour)) {
		t.Fatalf("expires %v, want now + 2h", got)
	}
	if _, err := w.staffResetter().WithTemporaryPasswordTTL(3*time.Hour).Handle(t.Context(), command.PlatformResetPasswordCommand{
		PersonID: exec.PersonID(), Actor: staffActor(t, false, person.ID(awID(9002)))}); err != nil {
		t.Fatal(err)
	}
	if got := w.got(t, exec.PersonID()).TemporaryPasswordExpiresAt(); !got.Equal(testNow.Add(3 * time.Hour)) {
		t.Fatalf("staff reset expires %v, want now + 3h", got)
	}
}

// The reset lifts the member's login lockout (review ACR-I3).
func TestAdminResetPassword_ClearsTheLoginLockout(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	admin := w.member(t, w.admin)
	exec := w.member(t, w.exec)
	personFor(t, w.persons, admin.PersonID())
	personFor(t, w.persons, exec.PersonID())
	w.lockOut(t, exec.PersonID())
	if _, err := w.resetter().Handle(t.Context(), command.AdminResetPasswordCommand{
		TenantID: awTenant, MembershipID: exec.ID(), Actor: w.adminOf(t, admin)}); err != nil {
		t.Fatal(err)
	}
	if got := w.got(t, exec.PersonID()); got.IsLocked(testNow) || got.FailedLoginCount() != 0 {
		t.Fatalf("after the reset: locked %v, %d failures", got.IsLocked(testNow), got.FailedLoginCount())
	}
}

// A saturated Argon2id gate refuses the reset (503 at the port) before anything changes.
func TestAdminResetPassword_RefusesWithErrBusyWhenTheGateIsSaturated(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	admin := w.member(t, w.admin)
	exec := w.member(t, w.exec)
	personFor(t, w.persons, admin.PersonID())
	target := personFor(t, w.persons, exec.PersonID())
	before := target.PasswordHash()

	_, err := w.resetter().WithArgonGate(saturatedGate(t)).Handle(t.Context(), command.AdminResetPasswordCommand{
		TenantID: awTenant, MembershipID: exec.ID(), Actor: w.adminOf(t, admin)})
	if !errors.Is(err, argon2.ErrBusy) {
		t.Fatalf("err = %v, want ErrBusy", err)
	}
	if got := w.got(t, exec.PersonID()); got.PasswordHash() != before || got.MustChangePassword() {
		t.Fatal("the password changed although the gate refused")
	}
}

// Who may reset whom (review ACR-C1, ACR-I2, ACR-M9). Every refusal is decided before an
// attempt is spent or a password hashed (ACR-M1, ACR-M3): the gate is saturated and the
// budget records every key, so a refusal that reached either would answer ErrBusy or
// leave a key.
func TestAdminResetPassword_Refusals(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	owner := w.member(t, w.owner)
	admin := w.member(t, w.admin)
	peer := w.member(t, w.admin)
	deputy := w.member(t, w.customRole(t, "Deputy", 5, permission.IdentityPermissions.Meta.TenantAdmin))
	hr := w.member(t, w.hr)
	exec := w.member(t, w.exec)
	inactive := w.memberSnap(t, membership.Snapshot{RoleAssignments: roleIDs(nil), Status: membership.StatusInactive})
	// (a person active in another company too is refused with ErrNotAllowedCrossCompany:
	// TestAdminCredentialChanges_PersonActiveInAnotherCompanyIsStaffs)
	spanning := w.member(t, w.exec)
	for _, m := range []*membership.Membership{owner, admin, peer, deputy, hr, exec, inactive, spanning} {
		personFor(t, w.persons, m.PersonID())
	}
	adminActor := w.adminOf(t, admin)
	r := authority.RankOwner.Int()
	impersonating, err := authority.NewActor(authority.ActorInput{MembershipID: owner.ID(), TenantID: awTenant, Rank: &r,
		EffectivePermissions: tenantAdminEffective(), IsImpersonation: true})
	if err != nil {
		t.Fatal(err)
	}
	limiter := &budget{allow: 100}
	h := w.resetterWithin(limiter).WithArgonGate(saturatedGate(t))
	reset := func(m membership.ID, a authority.Actor) error {
		_, err := h.Handle(t.Context(), command.AdminResetPasswordCommand{TenantID: awTenant, MembershipID: m, Actor: a})
		return err
	}
	cases := []struct {
		name string
		err  error
		want error
	}{
		{"the owner: staff only", reset(owner.ID(), adminActor), authority.ErrCredentialsStaffOnly},
		{"themself", reset(admin.ID(), adminActor), authority.ErrSelfTarget},
		{"a peer admin: lateral", reset(peer.ID(), adminActor), authority.ErrInsufficientRank},
		{"a senior admin: upward", reset(deputy.ID(), adminActor), authority.ErrInsufficientRank},
		{"an HR Manager holding users.update", reset(exec.ID(), w.hrActor(t, hr)), authority.ErrAdminTierOnly},
		{"without users.update", reset(exec.ID(), credActor(t, spanning, authority.RankUser)), authority.ErrNoAuthority},
		{"an impersonation session", reset(exec.ID(), impersonating), authority.ErrImpersonationNotAllowed},
		{"an inactive member", reset(inactive.ID(), adminActor), command.ErrCredentialsMemberInactive},
		{"no such member", reset(membership.ID(awID(4444)), adminActor), command.ErrUserNotFound},
	}
	for _, c := range cases {
		if !errors.Is(c.err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, c.err, c.want)
		}
	}
	if len(limiter.keys) != 0 {
		t.Errorf("refused resets spent %d attempts", len(limiter.keys))
	}
	for _, m := range []*membership.Membership{owner, admin, peer, deputy, hr, exec, inactive, spanning} {
		if w.got(t, m.PersonID()).MustChangePassword() {
			t.Errorf("a refused reset changed %s", m.ID())
		}
	}
}

// ADR 0079: a person Active in two companies has one sign-in for both, so neither company alone
// changes it: the company's reset, email edit and approval of the person's own email-change
// request answer ErrNotAllowedCrossCompany (LeadKart staff decide) and change nothing. Decided
// under the person row lock on the companies read there.
func TestAdminCredentialChanges_PersonActiveInAnotherCompanyIsStaffs(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	admin := w.member(t, w.admin)
	exec := w.member(t, w.exec)
	w.elsewhere(t, exec, membership.StatusActive)
	personFor(t, w.persons, admin.PersonID())
	personFor(t, w.persons, exec.PersonID())
	before := w.got(t, exec.PersonID())
	adminActor := w.adminOf(t, admin)

	if _, err := w.resetter().Handle(t.Context(), command.AdminResetPasswordCommand{TenantID: awTenant, MembershipID: exec.ID(), Actor: adminActor}); !errors.Is(err, command.ErrNotAllowedCrossCompany) {
		t.Fatalf("reset: %v, want ErrNotAllowedCrossCompany", err)
	}
	if err := w.emailEditor().Handle(t.Context(), command.ChangeUserEmailCommand{TenantID: awTenant, MembershipID: exec.ID(),
		Email: mustAddr(t, "moved@example.com"), Actor: adminActor}); !errors.Is(err, command.ErrNotAllowedCrossCompany) {
		t.Fatalf("edit: %v, want ErrNotAllowedCrossCompany", err)
	}
	got := w.got(t, exec.PersonID())
	if got.PasswordHash() != before.PasswordHash() || got.MustChangePassword() || !got.Email().Equal(before.Email()) || !got.SecurityStamp().Equal(before.SecurityStamp()) {
		t.Fatal("a refused change reached the sign-in of a person active in another company")
	}
	id, err := w.workflow().Create.Handle(t.Context(), command.CreateEmailChangeRequestCommand{TenantID: awTenant, MembershipID: exec.ID(),
		NewEmail: mustAddr(t, "again@example.com"), Reason: "typo", Actor: credActor(t, exec, authority.RankUser)})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := w.workflow().Decide.Handle(t.Context(), command.DecideEmailChangeRequestCommand{TenantID: awTenant, RequestID: id, Approve: true, Actor: adminActor}); !errors.Is(err, command.ErrNotAllowedCrossCompany) {
		t.Fatalf("the company's approval: %v, want ErrNotAllowedCrossCompany", err)
	}
	if r, _ := w.requests.GetByID(t.Context(), awTenant, id); r.State() != emailchange.StatePending || !w.got(t, exec.PersonID()).Email().Equal(before.Email()) {
		t.Fatal("the refused approval decided the request or changed the email")
	}
}

// Owner decision 2026-12-08 (review C1(a)): a membership elsewhere that is still current makes the
// person's login that company's too, switched off (Inactive) as much as Active: the company's reset
// and email edit answer ErrNotAllowedCrossCompany and change nothing. Before, a company could reset
// a person another company had switched off (or imported), sign in as them once that company
// activated them, and work there in their name.
func TestAdminCredentialChanges_SwitchedOffElsewhereIsStaffs(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	admin := w.member(t, w.admin)
	exec := w.member(t, w.exec)
	w.elsewhere(t, exec, membership.StatusInactive)
	personFor(t, w.persons, admin.PersonID())
	personFor(t, w.persons, exec.PersonID())
	before := w.got(t, exec.PersonID())
	adminActor := w.adminOf(t, admin)
	if _, err := w.resetter().Handle(t.Context(), command.AdminResetPasswordCommand{TenantID: awTenant, MembershipID: exec.ID(), Actor: adminActor}); !errors.Is(err, command.ErrNotAllowedCrossCompany) {
		t.Fatalf("reset: %v, want ErrNotAllowedCrossCompany", err)
	}
	if err := w.emailEditor().Handle(t.Context(), command.ChangeUserEmailCommand{TenantID: awTenant, MembershipID: exec.ID(),
		Email: mustAddr(t, "moved@example.com"), Actor: adminActor}); !errors.Is(err, command.ErrNotAllowedCrossCompany) {
		t.Fatalf("edit: %v, want ErrNotAllowedCrossCompany", err)
	}
	got := w.got(t, exec.PersonID())
	if got.PasswordHash() != before.PasswordHash() || got.MustChangePassword() || !got.Email().Equal(before.Email()) || !got.SecurityStamp().Equal(before.SecurityStamp()) {
		t.Fatal("a refused change reached the login of a person switched off in another company")
	}
}

// Only a Left membership elsewhere is not current (review ACR-I2 as amended): one who once worked
// for another company is still their current company's to reset and to edit.
func TestAdminCredentialChanges_LeftElsewhereStaysTheCompanys(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	admin := w.member(t, w.admin)
	exec := w.member(t, w.exec)
	w.elsewhere(t, exec, membership.StatusLeft)
	personFor(t, w.persons, admin.PersonID())
	personFor(t, w.persons, exec.PersonID())
	adminActor := w.adminOf(t, admin)
	if _, err := w.resetter().Handle(t.Context(), command.AdminResetPasswordCommand{TenantID: awTenant, MembershipID: exec.ID(), Actor: adminActor}); err != nil {
		t.Fatalf("reset: %v", err)
	}
	if err := w.emailEditor().Handle(t.Context(), command.ChangeUserEmailCommand{TenantID: awTenant, MembershipID: exec.ID(),
		Email: mustAddr(t, "moved@example.com"), Actor: adminActor}); err != nil {
		t.Fatalf("edit: %v", err)
	}
	wf := w.workflow()
	id, err := wf.Create.Handle(t.Context(), command.CreateEmailChangeRequestCommand{TenantID: awTenant, MembershipID: exec.ID(),
		NewEmail: mustAddr(t, "again@example.com"), Reason: "typo", Actor: credActor(t, exec, authority.RankUser)})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if r, _ := w.requests.GetByID(t.Context(), awTenant, id); r.Approver() != emailchange.ApproverCompany {
		t.Fatalf("approver %s, want company", r.Approver())
	}
	if err := wf.Decide.Handle(t.Context(), command.DecideEmailChangeRequestCommand{TenantID: awTenant, RequestID: id, Approve: true, Actor: adminActor}); err != nil {
		t.Fatalf("approve: %v", err)
	}
	if w.got(t, exec.PersonID()).Email().String() != "again@example.com" {
		t.Fatal("approval did not apply")
	}
}

func TestAdminResetPassword_AttemptBudgetPerActingAdmin(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	admin := w.member(t, w.admin)
	exec := w.member(t, w.exec)
	personFor(t, w.persons, admin.PersonID())
	personFor(t, w.persons, exec.PersonID())
	limiter := &budget{allow: 1}
	h := w.resetterWithin(limiter)
	cmd := command.AdminResetPasswordCommand{TenantID: awTenant, MembershipID: exec.ID(), Actor: w.adminOf(t, admin)}
	if _, err := h.Handle(t.Context(), cmd); err != nil {
		t.Fatal(err)
	}
	var tooMany *signin.TooManyAttemptsError
	if _, err := h.Handle(t.Context(), cmd); !errors.As(err, &tooMany) {
		t.Fatalf("second reset: %v, want signin.TooManyAttemptsError", err)
	}
	if limiter.keys[0] != admin.PersonID().String() {
		t.Fatalf("budget keyed by %q, want the admin's person", limiter.keys[0])
	}
}

func TestPlatformResetPassword_StaffResetsAnyoneButStaffOnlyBySuperUsers(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	owner := w.member(t, w.owner)
	personFor(t, w.persons, owner.PersonID())
	op := staffActor(t, false, person.ID(awID(9002)))
	h := w.staffResetter()
	if _, err := h.Handle(t.Context(), command.PlatformResetPasswordCommand{PersonID: owner.PersonID(), Actor: op}); err != nil {
		t.Fatalf("staff on a company owner: %v", err)
	}
	if !w.got(t, owner.PersonID()).MustChangePassword() {
		t.Fatal("not applied")
	}
	staffer := membership.UnmarshalFromDB(membership.Snapshot{ID: membership.ID(awID(9003)), PersonID: person.ID(awID(9004)),
		TenantID: tenant.ID(awID(9000)), Status: membership.StatusActive, JoinedAt: testNow})
	if err := w.members.Add(t.Context(), staffer); err != nil {
		t.Fatal(err)
	}
	personFor(t, w.persons, staffer.PersonID())
	if _, err := h.Handle(t.Context(), command.PlatformResetPasswordCommand{PersonID: staffer.PersonID(), Actor: op}); !errors.Is(err, authority.ErrInsufficientRank) {
		t.Fatalf("operator on staff: %v, want ErrInsufficientRank", err)
	}
	if _, err := h.Handle(t.Context(), command.PlatformResetPasswordCommand{PersonID: staffer.PersonID(), Actor: staffActor(t, true, person.ID(awID(9005)))}); err != nil {
		t.Fatalf("super user on staff: %v", err)
	}
	if _, err := h.Handle(t.Context(), command.PlatformResetPasswordCommand{PersonID: person.ID(awID(9002)), Actor: op}); !errors.Is(err, authority.ErrSelfTarget) {
		t.Fatalf("own person: %v, want ErrSelfTarget", err)
	}
	limiter := &budget{allow: 5}
	if _, err := w.staffResetterWithin(limiter).WithArgonGate(saturatedGate(t)).Handle(t.Context(),
		command.PlatformResetPasswordCommand{PersonID: staffer.PersonID(), Actor: op}); !errors.Is(err, authority.ErrInsufficientRank) || len(limiter.keys) != 0 {
		t.Fatalf("a refused staff reset: %v, %d attempts spent", err, len(limiter.keys))
	}
}

// becomesStaff is a membership store whose person becomes LeadKart staff (an active member of
// the platform tenant) once `after` cross-tenant lists have been read: the staff rule's first
// read and the guard's own read, before the person lock, see none; the read through the
// change's transaction, under the person lock, and every read after it see it.
type becomesStaff struct {
	*membershiptest.FakeRepository
	platform tenant.ID
	after    int
	reads    *int
}

func newBecomesStaff(inner *membershiptest.FakeRepository, platform tenant.ID) becomesStaff {
	return becomesStaff{FakeRepository: inner, platform: platform, after: 2, reads: new(int)}
}

func (s becomesStaff) ListAllForPerson(ctx context.Context, id person.ID) ([]*membership.Membership, error) {
	all, err := s.FakeRepository.ListAllForPerson(ctx, id)
	staff := *s.reads >= s.after
	*s.reads++
	if err != nil || !staff {
		return all, err
	}
	m, err := membership.New(membership.ID(awID(9050)), id, s.platform, membership.ID(""), awClock())
	return append(all, m), err
}

func (s becomesStaff) ListCurrentRefsForPersonInTx(ctx context.Context, id person.ID) ([]membership.Ref, error) {
	refs, err := s.FakeRepository.ListCurrentRefsForPersonInTx(ctx, id)
	if *s.reads >= s.after {
		refs = append(refs, membership.Ref{ID: membership.ID(awID(9050)), TenantID: s.platform, Status: membership.StatusActive})
	}
	return refs, err
}

// Re-review OOS-2: whether the target is LeadKart staff (a super user's only) is decided again
// once the person row is held: the person change guard re-reads the active memberships
// through the change's transaction and, when the target became staff since the rule decided,
// the rule decides again; a non-super operator is refused and nothing changes.
func TestStaffCredentialChanges_DecideTheTargetIsStaffUnderThePersonLock(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	exec := w.member(t, w.exec)
	before := personFor(t, w.persons, exec.PersonID())
	id, err := w.workflow().Create.Handle(t.Context(), command.CreateEmailChangeRequestCommand{TenantID: awTenant, MembershipID: exec.ID(),
		NewEmail: mustAddr(t, "asked@example.com"), Reason: "reason", Actor: credActor(t, exec, authority.RankUser)})
	if err != nil {
		t.Fatal(err)
	}
	platform := tenant.ID(awID(9000))
	guardOver := func(m becomesStaff) command.PersonChangeGuard {
		return command.NewPersonChangeGuard(fakeUoW{}, w.lock, m, w.roles, w.personsRepo(), awClock)
	}
	op := staffActor(t, false, person.ID(awID(9002)))

	resetStore := newBecomesStaff(w.members, platform)
	reset := command.NewPlatformResetPasswordHandler(guardOver(resetStore), resetStore, w.personsRepo(), w.families, tenanttest.NewFakeRepository(), unlimitedAttempts{}, awClock)
	if _, err := reset.Handle(t.Context(), command.PlatformResetPasswordCommand{PersonID: exec.PersonID(), Actor: op}); !errors.Is(err, authority.ErrInsufficientRank) {
		t.Fatalf("reset: %v, want ErrInsufficientRank", err)
	}
	editStore := newBecomesStaff(w.members, platform)
	edit := command.NewChangePersonEmailHandler(guardOver(editStore), editStore, w.personsRepo(), w.families, w.requestsRepo(), unlimitedAttempts{}, awClock)
	if err := edit.Handle(t.Context(), command.ChangePersonEmailCommand{PersonID: exec.PersonID(), Email: mustAddr(t, "edited@example.com"), Actor: op}); !errors.Is(err, authority.ErrInsufficientRank) {
		t.Fatalf("edit: %v, want ErrInsufficientRank", err)
	}
	decideStore := newBecomesStaff(w.members, platform)
	decide := command.NewEmailChangeRequestHandlers(guardOver(decideStore), fakeUoW{}, w.lock, decideStore, w.roles, w.personsRepo(), w.families, w.requestsRepo(), awClock,
		func() emailchange.ID { return emailchange.ID(ids.NewV7().String()) }).DecideAsStaff
	if err := decide.Handle(t.Context(), command.DecideAsStaffCommand{RequestID: id, Approve: true, Actor: op}); !errors.Is(err, authority.ErrInsufficientRank) {
		t.Fatalf("decide: %v, want ErrInsufficientRank", err)
	}
	got := w.got(t, exec.PersonID())
	if got.PasswordHash() != before.PasswordHash() || got.MustChangePassword() || got.Email().String() != before.Email().String() {
		t.Fatal("a refused staff change changed the person")
	}
	if r, _ := w.requests.GetByID(t.Context(), awTenant, id); r.State() != emailchange.StatePending {
		t.Fatalf("the request after a refused decision: %s", r.State())
	}
	// A super user still acts on staff.
	if _, err := reset.Handle(t.Context(), command.PlatformResetPasswordCommand{PersonID: exec.PersonID(), Actor: staffActor(t, true, person.ID(awID(9005)))}); err != nil {
		t.Fatalf("super user: %v", err)
	}
}

func TestChangeUserEmail_SetsTheEmailCancelsThePendingRequestAndEndsEverySession(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	admin := w.member(t, w.admin)
	exec := w.member(t, w.exec)
	other := w.member(t, w.exec)
	personFor(t, w.persons, admin.PersonID())
	personFor(t, w.persons, exec.PersonID())
	taken := personFor(t, w.persons, other.PersonID())
	fam := seedActiveFamily(t, w.families, exec.PersonID())
	if _, err := w.workflow().Create.Handle(t.Context(), command.CreateEmailChangeRequestCommand{TenantID: awTenant, MembershipID: exec.ID(),
		NewEmail: mustAddr(t, "wish@example.com"), Reason: "new name", Actor: credActor(t, exec, authority.RankUser)}); err != nil {
		t.Fatal(err)
	}
	adminActor := w.adminOf(t, admin)
	edit := func(addr email.Address) error {
		return w.emailEditor().Handle(t.Context(), command.ChangeUserEmailCommand{TenantID: awTenant, MembershipID: exec.ID(), Email: addr, Actor: adminActor})
	}
	if err := edit(taken.Email()); !errors.Is(err, command.ErrEmailTaken) {
		t.Fatalf("taken address: %v, want ErrEmailTaken", err)
	}
	*w.writes = nil
	if err := edit(mustAddr(t, "fixed@example.com")); err != nil {
		t.Fatal(err)
	}
	if len(*w.writes) == 0 || (*w.writes)[0] != "person" {
		t.Fatalf("writes %v: the person row is locked first (ACR-M5)", *w.writes)
	}
	got := w.got(t, exec.PersonID())
	if got.Email().String() != "fixed@example.com" {
		t.Fatalf("email %s", got.Email())
	}
	if f, _ := w.families.GetByID(t.Context(), fam); revokeReasonOf(f) != "email_changed" {
		t.Fatalf("family revocation %q, want email_changed", revokeReasonOf(f))
	}
	if _, err := w.requests.GetPendingForPerson(t.Context(), awTenant, exec.PersonID()); !errors.Is(err, emailchange.ErrNotFound) {
		t.Fatalf("the pending request survived a direct edit: %v", err)
	}
	var notified bool
	for _, e := range got.PullEvents() {
		if ev, ok := e.(person.EmailChangedEvent); ok && ev.NotifyMembershipID == exec.ID().String() && ev.By == admin.PersonID() {
			notified = true
		}
	}
	if !notified {
		t.Fatal("EmailChangedEvent does not name the admin and the member to tell")
	}
}

// The email edits are budgeted per acting person and a refusal spends nothing (review
// ACR-I1, ACR-M1); an HR Manager is refused (ACR-C1).
func TestChangeUserEmail_BudgetAndRefusals(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	admin := w.member(t, w.admin)
	hr := w.member(t, w.hr)
	exec := w.member(t, w.exec)
	owner := w.member(t, w.owner)
	for _, m := range []*membership.Membership{admin, hr, exec, owner} {
		personFor(t, w.persons, m.PersonID())
	}
	limiter := &budget{allow: 1}
	h := w.emailEditorWithin(limiter)
	edit := func(m membership.ID, a authority.Actor, addr string) error {
		return h.Handle(t.Context(), command.ChangeUserEmailCommand{TenantID: awTenant, MembershipID: m, Email: mustAddr(t, addr), Actor: a})
	}
	if err := edit(exec.ID(), w.hrActor(t, hr), "hr@example.com"); !errors.Is(err, authority.ErrAdminTierOnly) {
		t.Fatalf("HR Manager: %v, want ErrAdminTierOnly", err)
	}
	if err := edit(owner.ID(), w.adminOf(t, admin), "boss@example.com"); !errors.Is(err, authority.ErrCredentialsStaffOnly) {
		t.Fatalf("owner: %v, want ErrCredentialsStaffOnly", err)
	}
	if len(limiter.keys) != 0 {
		t.Fatalf("refusals spent %d attempts", len(limiter.keys))
	}
	if err := edit(exec.ID(), w.adminOf(t, admin), "one@example.com"); err != nil {
		t.Fatal(err)
	}
	var tooMany *signin.TooManyAttemptsError
	if err := edit(exec.ID(), w.adminOf(t, admin), "two@example.com"); !errors.As(err, &tooMany) {
		t.Fatalf("second edit: %v, want signin.TooManyAttemptsError", err)
	}
	staffLimiter := &budget{allow: 0}
	err := w.staffEmailEditorWithin(staffLimiter).Handle(t.Context(), command.ChangePersonEmailCommand{
		PersonID: exec.PersonID(), Email: mustAddr(t, "three@example.com"), Actor: staffActor(t, false, person.ID(awID(9002)))})
	if !errors.As(err, &tooMany) || staffLimiter.keys[0] != awID(9002) {
		t.Fatalf("staff edit over budget: %v %v", err, staffLimiter.keys)
	}
}

// A staff edit cancels the person's pending request in any company and writes the
// person row first (review ACR-M5).
func TestChangePersonEmail_CancelsAnyCompanysPendingRequest(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	exec := w.member(t, w.exec)
	personFor(t, w.persons, exec.PersonID())
	if _, err := w.workflow().Create.Handle(t.Context(), command.CreateEmailChangeRequestCommand{TenantID: awTenant, MembershipID: exec.ID(),
		NewEmail: mustAddr(t, "wish@example.com"), Reason: "new name", Actor: credActor(t, exec, authority.RankUser)}); err != nil {
		t.Fatal(err)
	}
	*w.writes = nil
	if err := w.staffEmailEditor().Handle(t.Context(), command.ChangePersonEmailCommand{PersonID: exec.PersonID(),
		Email: mustAddr(t, "staff@example.com"), Actor: staffActor(t, false, person.ID(awID(9002)))}); err != nil {
		t.Fatal(err)
	}
	if len(*w.writes) == 0 || (*w.writes)[0] != "person" {
		t.Fatalf("writes %v: the person row is written first", *w.writes)
	}
	if _, err := w.requests.GetPendingForPerson(t.Context(), awTenant, exec.PersonID()); !errors.Is(err, emailchange.ErrNotFound) {
		t.Fatalf("the pending request survived a staff edit: %v", err)
	}
}

func TestEmailChangeRequests_CompanyWorkflow(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	owner := w.member(t, w.owner)
	admin := w.member(t, w.admin)
	peer := w.member(t, w.admin)
	hr := w.member(t, w.hr)
	exec := w.member(t, w.exec)
	colleague := w.member(t, w.exec)
	for _, m := range []*membership.Membership{owner, admin, peer, hr, exec, colleague} {
		personFor(t, w.persons, m.PersonID())
	}
	wf := w.workflow()
	execActor := credActor(t, exec, authority.RankUser)
	adminActor := w.adminOf(t, admin)
	create := func(m *membership.Membership, a authority.Actor, addr string) (emailchange.ID, error) {
		return wf.Create.Handle(t.Context(), command.CreateEmailChangeRequestCommand{TenantID: awTenant, MembershipID: m.ID(), NewEmail: mustAddr(t, addr), Reason: "my new address", Actor: a})
	}
	decide := func(id emailchange.ID, a authority.Actor) error {
		return wf.Decide.Handle(t.Context(), command.DecideEmailChangeRequestCommand{TenantID: awTenant, RequestID: id, Approve: true, Actor: a})
	}

	first, err := create(exec, execActor, "one@example.com")
	if err != nil {
		t.Fatal(err)
	}
	second, err := create(exec, execActor, "two@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := w.requests.GetByID(t.Context(), awTenant, first); r.CancelCause() != emailchange.CancelSuperseded {
		t.Fatalf("first request: %s %s, want superseded", r.State(), r.CancelCause())
	}
	if queue := listDecidable(t, wf, adminActor); len(queue) != 1 || queue[0].ID() != second {
		t.Fatalf("admin queue: %v", queue)
	}
	for name, a := range map[string]authority.Actor{"the requester": execActor, "an HR Manager": w.hrActor(t, hr)} {
		if q := listDecidable(t, wf, a); len(q) != 0 {
			t.Errorf("%s sees the request in the approver queue", name)
		}
	}
	// the single read: the requester and a decider see it; a colleague and an HR Manager do not
	if err := authorizeView(t, wf, second, execActor); err != nil {
		t.Fatalf("requester reads own: %v", err)
	}
	if err := authorizeView(t, wf, second, adminActor); err != nil {
		t.Fatalf("decider reads: %v", err)
	}
	for name, a := range map[string]authority.Actor{"a colleague": credActor(t, colleague, authority.RankUser), "an HR Manager": w.hrActor(t, hr)} {
		if err := authorizeView(t, wf, second, a); !errors.Is(err, command.ErrEmailChangeRequestNotFound) {
			t.Errorf("%s reads: %v, want not found", name, err)
		}
	}
	if err := wf.Cancel.Handle(t.Context(), command.CancelEmailChangeRequestCommand{TenantID: awTenant, RequestID: second, Caller: admin.ID()}); !errors.Is(err, command.ErrEmailChangeRequestNotFound) {
		t.Fatalf("someone else cancels: %v", err)
	}
	if err := decide(second, execActor); !errors.Is(err, emailchange.ErrSelfDecision) {
		t.Fatalf("requester approves own: %v, want ErrSelfDecision", err)
	}
	if err := decide(second, w.hrActor(t, hr)); !errors.Is(err, command.ErrEmailChangeRequestNotFound) {
		t.Fatalf("HR Manager approves: %v, want not found (ACR-C1, ACR-M2)", err)
	}
	*w.writes = nil
	if err := decide(second, adminActor); err != nil {
		t.Fatal(err)
	}
	if len(*w.writes) < 2 || (*w.writes)[0] != "person" || (*w.writes)[1] != "request" {
		t.Fatalf("writes %v: the person row is locked before the request row (ACR-M5)", *w.writes)
	}
	if w.got(t, exec.PersonID()).Email().String() != "two@example.com" {
		t.Fatal("approval did not change the email")
	}
	if err := decide(second, adminActor); !errors.Is(err, emailchange.ErrNotPending) {
		t.Fatalf("a decided request decided again: %v, want ErrNotPending", err)
	}

	// a peer admin's request: no lateral decision, answered as no such request (ACR-M2)
	peerReq, err := create(peer, w.adminOf(t, peer), "peer@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if err := decide(peerReq, adminActor); !errors.Is(err, command.ErrEmailChangeRequestNotFound) {
		t.Fatalf("lateral approve: %v, want not found", err)
	}

	// the owner's own request is LeadKart staff's; the company admin is answered 404 (ACR-M2)
	ownerReq, err := create(owner, credActor(t, owner, authority.RankOwner, tenantAdminEffective()...), "boss@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := w.requests.GetByID(t.Context(), awTenant, ownerReq); r.Approver() != emailchange.ApproverPlatform {
		t.Fatalf("owner's request approver %s, want platform", r.Approver())
	}
	if err := decide(ownerReq, adminActor); !errors.Is(err, command.ErrEmailChangeRequestNotFound) {
		t.Fatalf("admin on the owner's request: %v, want not found", err)
	}
	staffQueue := query.NewListStaffEmailChangeRequestsHandler(w.requests)
	all, err := staffQueue.Handle(t.Context(), query.ListStaffEmailChangeRequestsQuery{PageSize: 50})
	if err != nil || len(all.Items) != 2 {
		t.Fatalf("staff queue (every pending): %v %v", all.Items, err)
	}
	platform, err := staffQueue.Handle(t.Context(), query.ListStaffEmailChangeRequestsQuery{Approver: emailchange.ApproverPlatform, PageSize: 50})
	if err != nil || len(platform.Items) != 1 || platform.Items[0].ID != ownerReq.String() {
		t.Fatalf("staff queue (platform): %v %v", platform.Items, err)
	}
	if _, err := staffQueue.Handle(t.Context(), query.ListStaffEmailChangeRequestsQuery{Approver: "nobody"}); !errors.Is(err, emailchange.ErrInvalid) {
		t.Fatalf("unknown approver: %v", err)
	}
	*w.writes = nil
	if err := wf.DecideAsStaff.Handle(t.Context(), command.DecideAsStaffCommand{RequestID: ownerReq, DecisionReason: "call us first", Actor: staffActor(t, false, person.ID(awID(9002)))}); err != nil {
		t.Fatal(err)
	}
	if len(*w.writes) < 2 || (*w.writes)[0] != "person" || (*w.writes)[1] != "request" {
		t.Fatalf("staff writes %v: the person row is locked before the request row (ACR-M5)", *w.writes)
	}
	if r, _ := w.requests.GetByID(t.Context(), awTenant, ownerReq); r.State() != emailchange.StateDenied || r.DecisionReason() != "call us first" {
		t.Fatalf("staff denial: %s %q", r.State(), r.DecisionReason())
	}
}

// Staff decide any company's request, but not their own, and an operator not a staff
// member's (super users only).
func TestEmailChangeRequests_StaffDecisionRules(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	exec := w.member(t, w.exec)
	personFor(t, w.persons, exec.PersonID())
	staffer := membership.UnmarshalFromDB(membership.Snapshot{ID: membership.ID(awID(9003)), PersonID: person.ID(awID(9004)),
		TenantID: tenant.ID(awID(9000)), Status: membership.StatusActive, JoinedAt: testNow})
	if err := w.members.Add(t.Context(), staffer); err != nil {
		t.Fatal(err)
	}
	personFor(t, w.persons, staffer.PersonID())
	wf := w.workflow()
	own, err := wf.Create.Handle(t.Context(), command.CreateEmailChangeRequestCommand{TenantID: staffer.TenantID(), MembershipID: staffer.ID(),
		NewEmail: mustAddr(t, "me@example.com"), Reason: "mine", Actor: credActor(t, staffer, authority.RankUser)})
	if err != nil {
		t.Fatal(err)
	}
	decide := func(id emailchange.ID, a authority.Actor) error {
		return wf.DecideAsStaff.Handle(t.Context(), command.DecideAsStaffCommand{RequestID: id, Approve: true, Actor: a})
	}
	if err := decide(own, staffActor(t, true, staffer.PersonID())); !errors.Is(err, authority.ErrSelfTarget) {
		t.Fatalf("staff on own request: %v, want ErrSelfTarget", err)
	}
	if err := decide(own, staffActor(t, false, person.ID(awID(9002)))); !errors.Is(err, authority.ErrInsufficientRank) {
		t.Fatalf("operator on a staff member's request: %v, want ErrInsufficientRank", err)
	}
	if err := decide(own, staffActor(t, true, person.ID(awID(9005)))); err != nil {
		t.Fatalf("super user: %v", err)
	}
	if w.got(t, staffer.PersonID()).Email().String() != "me@example.com" {
		t.Fatal("staff approval did not apply")
	}
}

func TestEmailChangeRequests_CreateRefusals(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	exec := w.member(t, w.exec)
	other := w.member(t, w.exec)
	inactive := w.memberSnap(t, membership.Snapshot{RoleAssignments: roleIDs(nil), Status: membership.StatusInactive})
	p := personFor(t, w.persons, exec.PersonID())
	taken := personFor(t, w.persons, other.PersonID())
	personFor(t, w.persons, inactive.PersonID())
	wf := w.workflow()
	create := func(m *membership.Membership, addr email.Address, reason string, a authority.Actor) error {
		_, err := wf.Create.Handle(t.Context(), command.CreateEmailChangeRequestCommand{TenantID: awTenant, MembershipID: m.ID(), NewEmail: addr, Reason: reason, Actor: a})
		return err
	}
	actor := credActor(t, exec, authority.RankUser)
	if err := create(exec, taken.Email(), "reason", actor); !errors.Is(err, command.ErrEmailTaken) {
		t.Fatalf("taken: %v", err)
	}
	// the whole request is validated before the address is looked up (ACR-I1)
	if err := create(exec, taken.Email(), "", actor); !errors.Is(err, emailchange.ErrInvalid) {
		t.Fatalf("taken address with no reason: %v, want ErrInvalid (never email_taken)", err)
	}
	if err := create(exec, p.Email(), "reason", actor); !errors.Is(err, emailchange.ErrSameEmail) {
		t.Fatalf("same: %v", err)
	}
	if err := create(inactive, mustAddr(t, "gone@example.com"), "reason", credActor(t, inactive, authority.RankUser)); !errors.Is(err, command.ErrCredentialsMemberInactive) {
		t.Fatalf("inactive requester: %v", err)
	}
	r := authority.RankOwner.Int()
	imp, _ := authority.NewActor(authority.ActorInput{MembershipID: exec.ID(), TenantID: awTenant, Rank: &r, IsImpersonation: true})
	if err := create(exec, mustAddr(t, "x@example.com"), "reason", imp); !errors.Is(err, authority.ErrImpersonationNotAllowed) {
		t.Fatalf("impersonation: %v", err)
	}
}

// Each request is budgeted per acting person, so email_taken is no unlimited oracle
// (review ACR-I1).
func TestEmailChangeRequests_CreateIsBudgetedPerActingPerson(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	exec := w.member(t, w.exec)
	other := w.member(t, w.exec)
	personFor(t, w.persons, exec.PersonID())
	taken := personFor(t, w.persons, other.PersonID())
	limiter := &budget{allow: 1}
	h := w.workflow().NewCreate(limiter) // command.CreateEmailChangeRequestHandler
	cmd := command.CreateEmailChangeRequestCommand{TenantID: awTenant, MembershipID: exec.ID(), NewEmail: taken.Email(), Reason: "probe", Actor: credActor(t, exec, authority.RankUser)}
	if _, err := h.Handle(t.Context(), cmd); !errors.Is(err, command.ErrEmailTaken) {
		t.Fatalf("first: %v", err)
	}
	var tooMany *signin.TooManyAttemptsError
	if _, err := h.Handle(t.Context(), cmd); !errors.As(err, &tooMany) {
		t.Fatalf("second: %v, want signin.TooManyAttemptsError", err)
	}
	if limiter.keys[0] != exec.PersonID().String() {
		t.Fatalf("budget keyed by %q, want the requester's person", limiter.keys[0])
	}
}

// A leaver's pending request is cancelled and a pending temporary password ends (review
// ACR-C2), in the deactivation.
func TestMarkMemberLeft_CancelsThePendingRequestAndEndsTheTemporaryPassword(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	admin := w.member(t, w.admin)
	exec := w.member(t, w.exec)
	personFor(t, w.persons, admin.PersonID())
	personFor(t, w.persons, exec.PersonID())
	wf := w.workflow()
	adminActor := w.adminOf(t, admin)
	if _, err := w.resetter().Handle(t.Context(), command.AdminResetPasswordCommand{TenantID: awTenant, MembershipID: exec.ID(), Actor: adminActor}); err != nil {
		t.Fatal(err)
	}
	id, err := wf.Create.Handle(t.Context(), command.CreateEmailChangeRequestCommand{TenantID: awTenant, MembershipID: exec.ID(),
		NewEmail: mustAddr(t, "leaving@example.com"), Reason: "reason", Actor: credActor(t, exec, authority.RankUser)})
	if err != nil {
		t.Fatal(err)
	}
	deact := command.NewMarkMemberLeftHandler(fakeUoW{}, w.lock, w.members, w.roles, w.personsRepo(), wf.Leavers, awClock)
	if err := deact.Handle(t.Context(), command.MarkMemberLeftCommand{TenantID: awTenant, MembershipID: exec.ID(), Reason: "left", Actor: adminActor}); err != nil {
		t.Fatal(err)
	}
	r, _ := w.requests.GetByID(t.Context(), awTenant, id)
	if r.CancelCause() != emailchange.CancelRequesterLeft {
		t.Fatalf("leaver's request: %s %s, want requester_left", r.State(), r.CancelCause())
	}
	if !w.got(t, exec.PersonID()).TemporaryPasswordExpired(testNow) {
		t.Fatal("the leaver's temporary password still signs in")
	}
}

// Re-review 2 RR2-M5: a member whose pending request their company decides is made a Company
// Owner: the request moves to staff in the assignment's transaction (its event tells staff).
// A role below that rank moves nothing.
func TestAssignUserRole_APromotedRequesterSendsTheRequestToStaff(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	owner := w.member(t, w.owner)
	admin := w.member(t, w.admin)
	personFor(t, w.persons, owner.PersonID())
	personFor(t, w.persons, admin.PersonID())
	wf := w.workflow()
	id, err := wf.Create.Handle(t.Context(), command.CreateEmailChangeRequestCommand{TenantID: awTenant, MembershipID: admin.ID(),
		NewEmail: mustAddr(t, "promoted@example.com"), Reason: "reason", Actor: w.adminOf(t, admin)})
	if err != nil {
		t.Fatal(err)
	}
	assign := command.NewAssignUserRoleHandler(fakeUoW{}, w.lock, w.members, w.roles, w.personsRepo(), wf.Rerouter, awClock)
	ownerActor := credActor(t, owner, authority.RankOwner, tenantAdminEffective()...)
	approver := func() emailchange.Approver {
		r, _ := w.requests.GetByID(t.Context(), awTenant, id)
		return r.Approver()
	}

	if err := assign.Handle(t.Context(), command.AssignUserRoleCommand{TenantID: awTenant, MembershipID: admin.ID(), RoleID: w.manager.ID(), Actor: ownerActor}); err != nil {
		t.Fatal(err)
	}
	if approver() != emailchange.ApproverCompany {
		t.Fatal("a role below the staff rank moved the request")
	}
	w.requests.Events = nil
	if err := assign.Handle(t.Context(), command.AssignUserRoleCommand{TenantID: awTenant, MembershipID: admin.ID(), RoleID: w.owner.ID(), Actor: ownerActor}); err != nil {
		t.Fatal(err)
	}
	if approver() != emailchange.ApproverPlatform {
		t.Fatal("the new owner's request is still the company's")
	}
	if len(w.requests.Events) != 1 {
		t.Fatalf("events %#v, want the one rerouted event", w.requests.Events)
	}
	if _, ok := w.requests.Events[0].(emailchange.ReroutedEvent); !ok {
		t.Fatalf("event %#v, want ReroutedEvent", w.requests.Events[0])
	}
}

// wantInitialPassword asserts the person's credential is now plain's hash, issued by the
// joining company as a must-change temporary password living ttl, with every family ended.
func wantInitialPassword(t *testing.T, got *person.Person, before person.SecurityStamp, plain string, ttl time.Duration,
	families *refreshtokentest.FakeRepository, fam refreshtoken.FamilyID, tenantID tenant.ID, membershipID membership.ID, by person.ID,
) {
	t.Helper()
	if err := argon2.Verify(plain, got.PasswordHash().String()); err != nil {
		t.Fatalf("the joining company's initial password does not sign in: %v", err)
	}
	if !got.MustChangePassword() || !got.TemporaryPasswordExpiresAt().Equal(testNow.Add(ttl)) {
		t.Fatalf("must change %v, expires %v, want true and now + %v", got.MustChangePassword(), got.TemporaryPasswordExpiresAt(), ttl)
	}
	if got.SecurityStamp().Equal(before) {
		t.Fatal("the security stamp did not rotate")
	}
	if f, _ := families.GetByID(t.Context(), fam); f == nil || !f.IsRevoked() || f.RevokeReason() != "joined_company" {
		t.Fatalf("the person's refresh family: revoked %v (%s), want revoked joined_company", f != nil && f.IsRevoked(), revokeReasonOf(f))
	}
	var issued bool
	for _, e := range got.PullEvents() {
		if ev, ok := e.(person.InitialPasswordIssuedEvent); ok {
			issued = ev.TenantID == tenantID.String() && ev.MembershipID == membershipID.String() && ev.By == by
		}
	}
	if !issued {
		t.Fatal("no InitialPasswordIssuedEvent naming the company, the membership and the issuer")
	}
}

// Re-review RR-C1: a person reused by POST /users does not keep the credential last set under
// another company's authority. Their own password (here one an ex-admin chose for them at a
// forced change) and an unused initial password stop signing in; the new admin's initial
// password replaces them, must be changed, lives the temporary-password lifetime; the stamp
// rotates and every session ends.
func TestCreateUser_ReturningPersonsCredentialIsTheJoiningCompanys(t *testing.T) {
	t.Parallel()
	const initial = "Tr0ub4dor&3-strong"
	for name, prior := range map[string]func(t *testing.T, p *person.Person){
		"a password they changed to (known to the previous admin)": func(t *testing.T, p *person.Person) {
			if err := p.ResetPasswordByAdmin(p.PasswordHash(), person.ID(awID(7001)), testNow.Add(-time.Hour), testNow.Add(-2*time.Hour)); err != nil {
				t.Fatal(err)
			}
			if err := p.ChangePassword(p.PasswordHash(), testNow.Add(-90*time.Minute)); err != nil {
				t.Fatal(err)
			}
		},
		"an initial password never used":          func(*testing.T, *person.Person) {},
		"another company's pending temporary one": nil,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newJoinWorld(t)
			addr := mustAddr(t, "returning@example.test")
			existing := newPersonWithEmail(t, addr.String(), "Returning", "Member")
			switch {
			case prior != nil:
				prior(t, existing)
			default:
				if err := existing.ResetPasswordByAdmin(existing.PasswordHash(), person.ID(awID(7001)), testNow.Add(time.Hour), testNow.Add(-time.Hour)); err != nil {
					t.Fatal(err)
				}
			}
			existing.PullEvents()
			before := existing.SecurityStamp()
			if err := w.persons.Add(t.Context(), existing); err != nil {
				t.Fatal(err)
			}
			fam := seedActiveFamily(t, w.families, existing.ID())
			res, err := w.create(t).WithTemporaryPasswordTTL(2*time.Hour).Handle(t.Context(), command.CreateUserCommand{Actor: w.admin, TenantID: awTenant,
				Email: addr, Password: initial, FirstName: "Returning", LastName: "Member"})
			if err != nil {
				t.Fatal(err)
			}
			wantInitialPassword(t, w.got(t, existing.ID()), before, initial, 2*time.Hour, w.families, fam, awTenant, res.MembershipID, w.adminPerson)
		})
	}
}

// Re-review OOS-1: registering a company whose owner is an existing person (active nowhere)
// replaces their credential with the onboarding password the same way.
func TestRegisterTenant_ReturningOwnersCredentialIsTheNewCompanys(t *testing.T) {
	t.Parallel()
	deps := b2NewRegisterDeps()
	cmd := b2RegisterCmd(t)
	existing := b2PrebuiltPerson(t, cmd.AdminEmail, person.ID(awID(7101)))
	if err := existing.ChangePassword(existing.PasswordHash(), testNow.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	existing.PullEvents()
	before := existing.SecurityStamp()
	if err := deps.persons.Add(t.Context(), existing); err != nil {
		t.Fatal(err)
	}
	families := refreshtokentest.NewFakeRepository()
	fam := seedActiveFamily(t, families, existing.ID())
	deps.families = families
	out, err := b2NewRegisterHandler(deps).WithTemporaryPasswordTTL(3*time.Hour).Handle(t.Context(), cmd)
	if err != nil {
		t.Fatal(err)
	}
	got, err := deps.persons.GetByID(t.Context(), existing.ID())
	if err != nil {
		t.Fatal(err)
	}
	wantInitialPassword(t, got, before, cmd.AdminPassword, 3*time.Hour, families, fam, out.TenantID, out.MembershipID, "")
}
