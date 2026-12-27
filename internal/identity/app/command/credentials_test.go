package command_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/faketest"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/impersonationrefusal"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/argon2"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/emailchange"
	"github.com/leadkart/leadkart-go/internal/identity/domain/emailchange/emailchangetest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login/logintest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership/membershiptest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person/persontest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken/refreshtokentest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/signin"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant/tenanttest"
)

// credWorld is the ADR 0078 fixture: the authority world, real person and family fakes,
// and every member's person seeded. Every person and request row write is recorded in
// order (writes), so the lock order is observable.
type credWorld struct {
	*authzWorld
	persons  *persontest.FakeRepository
	logins   *logintest.FakeRepository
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

func (o orderedPersons) GetByIDExclusive(ctx context.Context, id person.ID) (*person.Person, error) {
	*o.writes = append(*o.writes, "person")
	return o.FakeRepository.GetByIDExclusive(ctx, id)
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

func (o orderedRequests) UpdateByID(ctx context.Context, tenantID tenancy.ID, id emailchange.ID, fn func(*emailchange.Request) (bool, error)) error {
	*o.writes = append(*o.writes, "request")
	return o.FakeRepository.UpdateByID(ctx, tenantID, id, fn)
}

func newCredWorld(t *testing.T) *credWorld {
	t.Helper()
	w := &credWorld{authzWorld: newAuthzWorld(t), persons: persontest.NewFakeRepository(), logins: logintest.NewFakeRepository(),
		families: refreshtokentest.NewFakeRepository(), requests: emailchangetest.NewFakeRepository(), writes: &[]string{}}
	p := permission.IdentityPermissions
	w.hr = w.customRole(t, "HR Manager", role.HierarchyLevelManager, p.Users.View, p.Users.Update)
	w.guard = command.NewPersonChangeGuard(fakeUoW{}, w.lock, w.members, w.roles, w.personsRepo(), w.logins, testNewStamp, awClock)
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
func (w *credWorld) elsewhere(t *testing.T, m *membership.Membership, s membership.Status) *membership.Membership {
	t.Helper()
	w.next++
	other := membership.UnmarshalFromDB(membership.Snapshot{ID: memberid.ID(awID(w.next)), PersonID: m.PersonID(),
		TenantID: tenancy.ID(awID(8000)), Status: s, JoinedAt: testNow})
	if err := w.members.Add(t.Context(), other); err != nil {
		t.Fatal(err)
	}
	return other
}

// loginState is what a login holds, comparable: the zero value is no login.
type loginState struct {
	hash       person.PasswordHash
	stamp      person.SecurityStamp
	mustChange bool
	expires    time.Time
}

// loginOf is the state of membership id's login now (zero when it has none).
func (w *credWorld) loginOf(t *testing.T, id memberid.ID) loginState {
	t.Helper()
	l, err := w.logins.GetByID(t.Context(), id)
	if errors.Is(err, login.ErrNotFound) {
		return loginState{}
	}
	if err != nil {
		t.Fatal(err)
	}
	return loginState{hash: l.PasswordHash(), stamp: l.SecurityStamp(), mustChange: l.MustChangePassword(), expires: l.TemporaryPasswordExpiresAt()}
}

// signsIn reports whether plain is the password of membership id's login.
func (w *credWorld) signsIn(t *testing.T, id memberid.ID, plain string) bool {
	t.Helper()
	h := w.loginOf(t, id).hash
	return !h.IsZero() && argon2.Verify(plain, h.String()) == nil
}

// memberPassword is the password every member's login holds once given one (withPassword).
const memberPassword = "Member-Own-Passw0rd"

// withPassword gives m's login memberPassword as the member's own.
func (w *credWorld) withPassword(t *testing.T, m *membership.Membership) {
	t.Helper()
	seedPassword(t, w.logins, m, memberPassword)
}

// ownerOf is the person m belongs to now (an email change moves it).
func (w *credWorld) ownerOf(t *testing.T, m *membership.Membership) *person.Person {
	t.Helper()
	cur, err := w.members.GetByID(t.Context(), m.TenantID(), m.ID())
	if err != nil {
		t.Fatal(err)
	}
	return w.got(t, cur.PersonID())
}

// lockOut registers MaxFailedLogins wrong passwords on m's login.
func (w *credWorld) lockOut(t *testing.T, m *membership.Membership) {
	t.Helper()
	err := w.logins.UpdateByID(t.Context(), login.OwnerOf(m), func(l *login.Login) (bool, error) {
		for range person.MaxFailedLogins {
			l.RegisterFailedLogin(testNow)
		}
		return true, nil
	})
	if err != nil || !w.locked(t, m) {
		t.Fatalf("lock out: %v", err)
	}
}

// locked reports whether m's login is locked now.
func (w *credWorld) locked(t *testing.T, m *membership.Membership) bool {
	t.Helper()
	l, err := w.logins.GetByID(t.Context(), m.ID())
	if err != nil {
		t.Fatal(err)
	}
	return l.IsLocked(testNow) || l.FailedLoginCount() != 0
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
	a, err := authority.NewActor(authority.ActorInput{MembershipID: memberid.ID(awID(9001)), TenantID: tenancy.ID(awID(9000)), Rank: &r,
		IsPlatformOperator: !super, IsSuperUser: super, EffectivePermissions: []string{permission.IdentityPermissions.Platform.UsersManage},
		OperatorPersonID: who, PlatformTenantID: tenancy.ID(awID(9000))})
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
	return command.NewAdminResetPasswordHandler(w.guard, w.personsRepo(), w.logins, testNewStamp, w.families, tenanttest.NewFakeRepository(), attempts, awClock)
}

// The helpers below are the handlers on a budget that allows every attempt (a test that is not
// about the budget); the Within variants take the budget under test (re-review 4 R4: the budget
// is a required constructor argument).
func (w *credWorld) staffResetter() command.PlatformResetPasswordHandler {
	return w.staffResetterWithin(unlimitedAttempts{})
}

func (w *credWorld) staffResetterWithin(attempts command.AttemptLimiter) command.PlatformResetPasswordHandler {
	return command.NewPlatformResetPasswordHandler(w.guard, w.members, w.personsRepo(), w.logins, testNewStamp, w.families, tenanttest.NewFakeRepository(), attempts, awClock)
}

func (w *credWorld) emailEditor() command.ChangeUserEmailHandler {
	return w.emailEditorWithin(unlimitedAttempts{})
}

func (w *credWorld) emailEditorWithin(attempts command.AttemptLimiter) command.ChangeUserEmailHandler {
	return command.NewChangeUserEmailHandler(w.guard, w.following(), w.personsRepo(), w.logins, testNewStamp, w.families, w.requestsRepo(), attempts, awClock, newTestPersonID)
}

// followingLogins is the membership store whose login follows a membership that moves to another
// person (an email change), as the login adapter reads the owner through the membership.
type followingLogins struct {
	*membershiptest.FakeRepository
	logins *logintest.FakeRepository
}

func (f followingLogins) UpdateByID(ctx context.Context, tenantID tenancy.ID, id memberid.ID, fn func(*membership.Membership) (bool, error)) error {
	var written *membership.Membership
	err := f.FakeRepository.UpdateByID(ctx, tenantID, id, func(m *membership.Membership) (bool, error) {
		ok, err := fn(m)
		if ok && err == nil {
			written = m
		}
		return ok, err
	})
	if err == nil && written != nil {
		f.logins.Move(id, login.OwnerOf(written))
	}
	return err
}

// following is w.members with the logins following their membership.
func (w *credWorld) following() followingLogins {
	return followingLogins{FakeRepository: w.members, logins: w.logins}
}

func (w *credWorld) staffEmailEditor() command.ChangePersonEmailHandler {
	return w.staffEmailEditorWithin(unlimitedAttempts{})
}

func (w *credWorld) staffEmailEditorWithin(attempts command.AttemptLimiter) command.ChangePersonEmailHandler {
	return command.NewChangePersonEmailHandler(w.guard, w.members, w.personsRepo(), w.logins, testNewStamp, w.families, w.requestsRepo(), attempts, awClock)
}

// workflowRig is the email-change workflow with the caller's request on an unlimited budget.
type workflowRig struct {
	command.EmailChangeRequestHandlers
	Create command.CreateEmailChangeRequestHandler
}

func (w *credWorld) workflow() workflowRig {
	wf := command.NewEmailChangeRequestHandlers(w.guard, fakeUoW{}, w.lock, w.following(), w.roles, w.personsRepo(), w.logins, testNewStamp, w.families, w.requestsRepo(), awClock,
		func() emailchange.ID { return emailchange.ID(ids.NewV7().String()) }, func() person.ID { return person.ID(ids.NewV7().String()) })
	return workflowRig{EmailChangeRequestHandlers: wf, Create: wf.NewCreate(unlimitedAttempts{})}
}

func (w *credWorld) listDecidable(t *testing.T, a authority.Actor) []query.EmailChangeRequestView {
	t.Helper()
	h := query.NewDecidableEmailChangeRequestsHandler(fakeUoW{}, w.requestsRepo(), command.NewAuthorityReads(w.following(), w.roles, w.personsRepo()), awClock)
	res, err := h.Handle(t.Context(), query.DecidableEmailChangeRequestsQuery{TenantID: awTenant, Actor: a, PageSize: 50})
	if err != nil {
		t.Fatal(err)
	}
	return res.Items
}

func authorizeView(t *testing.T, wf workflowRig, id emailchange.ID, a authority.Actor) error {
	t.Helper()
	return wf.Authorize.Handle(t.Context(), command.AuthorizeEmailChangeRequestViewCommand{TenantID: awTenant, RequestID: id, Actor: a})
}

// newTestPersonID mints the id of a person an email change creates.
func newTestPersonID() person.ID { return person.ID(ids.NewV7().String()) }

func (w *credWorld) adminOf(t *testing.T, m *membership.Membership) authority.Actor {
	t.Helper()
	return credActor(t, m, authority.RankAdmin, tenantAdminEffective()...)
}

func TestAdminResetPassword_ReplacesThePasswordForcesAChangeAndEndsTheCompanysSessions(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	admin := w.member(t, w.admin)
	exec := w.member(t, w.exec)
	personFor(t, w.persons, admin.PersonID())
	personFor(t, w.persons, exec.PersonID())
	w.withPassword(t, exec)
	before := w.loginOf(t, exec.ID())
	fam := seedFamilyIn(t, w.families, exec.PersonID(), awTenant)

	temp, err := w.resetter().Handle(t.Context(), command.AdminResetPasswordCommand{
		TenantID: awTenant, MembershipID: exec.ID(), Actor: w.adminOf(t, admin)})
	if err != nil {
		t.Fatal(err)
	}
	if len(temp) < 16 || !strings.ContainsFunc(temp, unicode.IsUpper) || !strings.ContainsFunc(temp, unicode.IsLower) ||
		!strings.ContainsFunc(temp, unicode.IsDigit) || strings.ContainsAny(temp, "0O1lI*_`~") {
		t.Fatalf("temporary password %q does not meet the rules", temp)
	}
	got := w.loginOf(t, exec.ID())
	if got.hash == before.hash || !got.mustChange || !w.signsIn(t, exec.ID(), temp) {
		t.Fatal("the password was not replaced with a forced change")
	}
	if !got.expires.Equal(testNow.Add(command.DefaultTemporaryPasswordTTL)) {
		t.Fatalf("temporary password expires %v, want now + %v", got.expires, command.DefaultTemporaryPasswordTTL)
	}
	f, _ := w.families.GetByID(t.Context(), fam)
	if revokeReasonOf(f) != "password_reset" {
		t.Fatalf("family revocation %q, want password_reset", revokeReasonOf(f))
	}
	var reset bool
	for _, e := range w.logins.Events {
		if ev, ok := e.(login.PasswordResetByAdminEvent); ok && ev.By == admin.PersonID() && ev.Owner.MembershipID == exec.ID() {
			reset = true
		}
	}
	if !reset {
		t.Fatal("PasswordResetByAdminEvent naming the admin and the membership not recorded")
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
	if got := w.loginOf(t, exec.ID()).expires; !got.Equal(testNow.Add(2 * time.Hour)) {
		t.Fatalf("expires %v, want now + 2h", got)
	}
	if _, err := w.staffResetter().WithTemporaryPasswordTTL(3*time.Hour).Handle(t.Context(), command.PlatformResetPasswordCommand{
		PersonID: exec.PersonID(), Actor: staffActor(t, false, person.ID(awID(9002)))}); err != nil {
		t.Fatal(err)
	}
	if got := w.loginOf(t, exec.ID()).expires; !got.Equal(testNow.Add(3 * time.Hour)) {
		t.Fatalf("staff reset expires %v, want now + 3h", got)
	}
}

// The reset lifts the member's lockout on this company's login (review ACR-I3) and never on
// their login in another company (ADR 0079 amendment, fix round 1, I4: the lock is per login, and
// only that company's admin reset clears it).
func TestAdminResetPassword_ClearsThisCompanysLoginLockoutOnly(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	admin := w.member(t, w.admin)
	exec := w.member(t, w.exec)
	personFor(t, w.persons, admin.PersonID())
	personFor(t, w.persons, exec.PersonID())
	z := w.elsewhere(t, exec, membership.StatusActive)
	w.withPassword(t, z)
	w.lockOut(t, exec)
	w.lockOut(t, z)
	if _, err := w.resetter().Handle(t.Context(), command.AdminResetPasswordCommand{
		TenantID: awTenant, MembershipID: exec.ID(), Actor: w.adminOf(t, admin)}); err != nil {
		t.Fatal(err)
	}
	if w.locked(t, exec) {
		t.Fatal("after the reset this company's login is still locked")
	}
	if !w.locked(t, z) {
		t.Fatal("the reset in this company cleared the member's lock in another company")
	}
}

// A saturated Argon2id gate refuses the reset (503 at the port) before anything changes.
func TestAdminResetPassword_RefusesWithErrBusyWhenTheGateIsSaturated(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	admin := w.member(t, w.admin)
	exec := w.member(t, w.exec)
	personFor(t, w.persons, admin.PersonID())
	personFor(t, w.persons, exec.PersonID())
	w.withPassword(t, exec)
	before := w.loginOf(t, exec.ID())

	_, err := w.resetter().WithArgonGate(saturatedGate(t)).Handle(t.Context(), command.AdminResetPasswordCommand{
		TenantID: awTenant, MembershipID: exec.ID(), Actor: w.adminOf(t, admin)})
	if !errors.Is(err, argon2.ErrBusy) {
		t.Fatalf("err = %v, want ErrBusy", err)
	}
	if w.loginOf(t, exec.ID()) != before {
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
	reset := func(m memberid.ID, a authority.Actor) error {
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
		{"an impersonation session", reset(exec.ID(), impersonating), impersonationrefusal.Err},
		{"an inactive member", reset(inactive.ID(), adminActor), command.ErrCredentialsMemberInactive},
		{"no such member", reset(memberid.ID(awID(4444)), adminActor), command.ErrUserNotFound},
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
		if w.loginOf(t, m.ID()) != (loginState{}) {
			t.Errorf("a refused reset changed %s", m.ID())
		}
	}
}

// ADR 0079 amendment, goals 3 to 5: a login is (company, email), so company X's admin acts on X's
// login of a person who is also in company Y without asking anyone (not_allowed_cross_company is
// gone): a reset, a new temporary password, an email change and a switch-off all apply. None
// reaches Y: the person's login there keeps its password and stamp, Y's sessions survive, and the
// person keeps the old email in Y.
func TestAdminCredentialChanges_ReachOnlyThisCompanysLogin(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	admin := w.member(t, w.admin)
	exec := w.member(t, w.exec)
	inY := w.elsewhere(t, exec, membership.StatusActive)
	personFor(t, w.persons, admin.PersonID())
	p := personFor(t, w.persons, exec.PersonID())
	w.withPassword(t, exec)
	seedPassword(t, w.logins, inY, "Y-Own-Passw0rd")
	yBefore := w.loginOf(t, inY.ID())
	yFamily := seedFamilyIn(t, w.families, p.ID(), inY.TenantID())
	adminActor := w.adminOf(t, admin)

	if _, err := w.resetter().Handle(t.Context(), command.AdminResetPasswordCommand{TenantID: awTenant, MembershipID: exec.ID(), Actor: adminActor}); err != nil {
		t.Fatalf("reset: %v", err)
	}
	temp, err := w.resetter().Handle(t.Context(), command.AdminResetPasswordCommand{TenantID: awTenant, MembershipID: exec.ID(), Actor: adminActor})
	if err != nil || !w.signsIn(t, exec.ID(), temp) {
		t.Fatalf("a second temporary password: %v", err)
	}
	if err := w.emailEditor().Handle(t.Context(), command.ChangeUserEmailCommand{TenantID: awTenant, MembershipID: exec.ID(),
		Email: mustAddr(t, "moved@example.com"), Actor: adminActor}); err != nil {
		t.Fatalf("edit: %v", err)
	}
	if err := w.switchOffer(w.workflow()).Handle(t.Context(), command.SwitchOffUserCommand{TenantID: awTenant, MembershipID: exec.ID(), Reason: "on leave", Actor: adminActor}); err != nil {
		t.Fatalf("switch off: %v", err)
	}

	if w.loginOf(t, inY.ID()) != yBefore || !w.signsIn(t, inY.ID(), "Y-Own-Passw0rd") {
		t.Fatal("company X's changes reached the person's login in Y")
	}
	if f, _ := w.families.GetByID(t.Context(), yFamily); f == nil || f.IsRevoked() {
		t.Fatalf("Y's session ended: %q", revokeReasonOf(f))
	}
	if got := w.ownerOf(t, inY); got.ID() != p.ID() || !got.Email().Equal(p.Email()) {
		t.Fatalf("Y's membership is %s's (%s), want the person's with the old email", got.ID(), got.Email())
	}
	if got := w.ownerOf(t, exec); got.Email().String() != "moved@example.com" || got.ID() == p.ID() {
		t.Fatalf("X's membership is %s's (%s), want the new address's person", got.ID(), got.Email())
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
	if !w.loginOf(t, owner.ID()).mustChange {
		t.Fatal("not applied")
	}
	staffer := membership.UnmarshalFromDB(membership.Snapshot{ID: memberid.ID(awID(9003)), PersonID: person.ID(awID(9004)),
		TenantID: tenancy.ID(awID(9000)), Status: membership.StatusActive, JoinedAt: testNow})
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
	var tooMany *signin.TooManyAttemptsError
	if _, err := w.staffResetterWithin(&budget{allow: 0}).Handle(t.Context(),
		command.PlatformResetPasswordCommand{PersonID: owner.PersonID(), Actor: op}); !errors.As(err, &tooMany) {
		t.Fatalf("operator out of budget: %v, want signin.TooManyAttemptsError", err)
	}
}

// ADR 0079 amendment, goal 8 (the design's forgot password; ADR 0078 left the reset to staff):
// staff set the temporary password on the companies ticked only, every current one when none is
// ticked; the others keep their login and sessions. A ticked membership that is not one of the
// person's current ones refuses the whole reset.
func TestPlatformResetPassword_SetsThePasswordOnTheTickedCompaniesOnly(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	exec := w.member(t, w.exec)
	inY := w.elsewhere(t, exec, membership.StatusActive)
	p := personFor(t, w.persons, exec.PersonID())
	w.withPassword(t, exec)
	seedPassword(t, w.logins, inY, "Y-Own-Passw0rd")
	yBefore := w.loginOf(t, inY.ID())
	yFamily := seedFamilyIn(t, w.families, p.ID(), inY.TenantID())
	xFamily := seedFamilyIn(t, w.families, p.ID(), awTenant)
	op := staffActor(t, false, person.ID(awID(9002)))

	temp, err := w.staffResetter().Handle(t.Context(), command.PlatformResetPasswordCommand{PersonID: p.ID(), MembershipIDs: []memberid.ID{exec.ID()}, Actor: op})
	if err != nil {
		t.Fatal(err)
	}
	if !w.signsIn(t, exec.ID(), temp) || !w.loginOf(t, exec.ID()).mustChange {
		t.Fatal("the ticked company's login does not hold the temporary password")
	}
	if w.loginOf(t, inY.ID()) != yBefore {
		t.Fatal("the reset reached the company not ticked")
	}
	if f, _ := w.families.GetByID(t.Context(), xFamily); revokeReasonOf(f) != "password_reset" {
		t.Fatalf("the ticked company's session: %q, want password_reset", revokeReasonOf(f))
	}
	if f, _ := w.families.GetByID(t.Context(), yFamily); f == nil || f.IsRevoked() {
		t.Fatal("the session of the company not ticked ended")
	}

	if _, err := w.staffResetter().Handle(t.Context(), command.PlatformResetPasswordCommand{PersonID: p.ID(), MembershipIDs: []memberid.ID{memberid.ID(awID(4444))}, Actor: op}); !errors.Is(err, command.ErrUserNotFound) {
		t.Fatalf("a membership not the person's: %v, want ErrUserNotFound", err)
	}
	if w.loginOf(t, inY.ID()) != yBefore {
		t.Fatal("a refused reset changed a login")
	}
	all, err := w.staffResetter().Handle(t.Context(), command.PlatformResetPasswordCommand{PersonID: p.ID(), Actor: op})
	if err != nil || !w.signsIn(t, exec.ID(), all) || !w.signsIn(t, inY.ID(), all) {
		t.Fatalf("none ticked: %v, want every current company's login reset", err)
	}
}

// becomesStaff is a membership store whose person becomes LeadKart staff (an active member of
// the platform tenant) once `after` cross-tenant lists have been read: the staff rule's first
// read and the guard's own read, before the person lock, see none; the read through the
// change's transaction, under the person lock, and every read after it see it.
type becomesStaff struct {
	*membershiptest.FakeRepository
	platform tenancy.ID
	after    int
	reads    *int
}

func newBecomesStaff(inner *membershiptest.FakeRepository, platform tenancy.ID) becomesStaff {
	return becomesStaff{FakeRepository: inner, platform: platform, after: 2, reads: new(int)}
}

func (s becomesStaff) ListAllForPerson(ctx context.Context, id person.ID) ([]*membership.Membership, error) {
	all, err := s.FakeRepository.ListAllForPerson(ctx, id)
	staff := *s.reads >= s.after
	*s.reads++
	if err != nil || !staff {
		return all, err
	}
	m, err := membership.New(memberid.ID(awID(9050)), id, s.platform, memberid.ID(""), awClock())
	return append(all, m), err
}

func (s becomesStaff) ListCurrentRefsForPersonInTx(ctx context.Context, id person.ID) ([]membership.Ref, error) {
	refs, err := s.FakeRepository.ListCurrentRefsForPersonInTx(ctx, id)
	if *s.reads >= s.after {
		refs = append(refs, membership.Ref{ID: memberid.ID(awID(9050)), TenantID: s.platform, Status: membership.StatusActive})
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
	w.withPassword(t, exec)
	loginBefore := w.loginOf(t, exec.ID())
	id, err := w.workflow().Create.Handle(t.Context(), command.CreateEmailChangeRequestCommand{TenantID: awTenant, MembershipID: exec.ID(),
		NewEmail: mustAddr(t, faketest.New(t).Email("asked")), Reason: "reason", Actor: credActor(t, exec, authority.RankUser)})
	if err != nil {
		t.Fatal(err)
	}
	platform := tenancy.ID(awID(9000))
	guardOver := func(m becomesStaff) command.PersonChangeGuard {
		return command.NewPersonChangeGuard(fakeUoW{}, w.lock, m, w.roles, w.personsRepo(), w.logins, testNewStamp, awClock)
	}
	op := staffActor(t, false, person.ID(awID(9002)))

	resetStore := newBecomesStaff(w.members, platform)
	reset := command.NewPlatformResetPasswordHandler(guardOver(resetStore), resetStore, w.personsRepo(), w.logins, testNewStamp, w.families, tenanttest.NewFakeRepository(), unlimitedAttempts{}, awClock)
	if _, err := reset.Handle(t.Context(), command.PlatformResetPasswordCommand{PersonID: exec.PersonID(), Actor: op}); !errors.Is(err, authority.ErrInsufficientRank) {
		t.Fatalf("reset: %v, want ErrInsufficientRank", err)
	}
	editStore := newBecomesStaff(w.members, platform)
	edit := command.NewChangePersonEmailHandler(guardOver(editStore), editStore, w.personsRepo(), w.logins, testNewStamp, w.families, w.requestsRepo(), unlimitedAttempts{}, awClock)
	if err := edit.Handle(t.Context(), command.ChangePersonEmailCommand{PersonID: exec.PersonID(), Email: mustAddr(t, faketest.New(t).Email("edited")), Actor: op}); !errors.Is(err, authority.ErrInsufficientRank) {
		t.Fatalf("edit: %v, want ErrInsufficientRank", err)
	}
	decideStore := newBecomesStaff(w.members, platform)
	decide := command.NewEmailChangeRequestHandlers(guardOver(decideStore), fakeUoW{}, w.lock, decideStore, w.roles, w.personsRepo(), w.logins, testNewStamp, w.families, w.requestsRepo(), awClock,
		func() emailchange.ID { return emailchange.ID(ids.NewV7().String()) }, func() person.ID { return person.ID(ids.NewV7().String()) }).DecideAsStaff
	if err := decide.Handle(t.Context(), command.DecideAsStaffCommand{RequestID: id, Approve: true, Actor: op}); !errors.Is(err, authority.ErrInsufficientRank) {
		t.Fatalf("decide: %v, want ErrInsufficientRank", err)
	}
	if got := w.got(t, exec.PersonID()); w.loginOf(t, exec.ID()) != loginBefore || got.Email().String() != before.Email().String() {
		t.Fatal("a refused staff change changed the person or their login")
	}
	if r, _ := w.requests.GetByID(t.Context(), awTenant, id); r.State() != emailchange.StatePending {
		t.Fatalf("the request after a refused decision: %s", r.State())
	}
	// A super user still acts on staff.
	if _, err := reset.Handle(t.Context(), command.PlatformResetPasswordCommand{PersonID: exec.PersonID(), Actor: staffActor(t, true, person.ID(awID(9005)))}); err != nil {
		t.Fatalf("super user: %v", err)
	}
}

// ADR 0079 amendment, goal 5: a company's email edit moves its membership (and its login) to the
// person who holds the new address, created when there is none; the person it leaves keeps the old
// address and every other company. Their pending request in the company is cancelled and their
// session there ends.
func TestChangeUserEmail_MovesTheMembershipCancelsThePendingRequestAndEndsTheSession(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	admin := w.member(t, w.admin)
	exec := w.member(t, w.exec)
	other := w.member(t, w.exec)
	personFor(t, w.persons, admin.PersonID())
	from := personFor(t, w.persons, exec.PersonID())
	taken := personFor(t, w.persons, other.PersonID())
	w.withPassword(t, exec)
	stamp := w.loginOf(t, exec.ID()).stamp
	fam := seedFamilyIn(t, w.families, from.ID(), awTenant)
	if _, err := w.workflow().Create.Handle(t.Context(), command.CreateEmailChangeRequestCommand{TenantID: awTenant, MembershipID: exec.ID(),
		NewEmail: mustAddr(t, faketest.New(t).Email("wish")), Reason: "new name", Actor: credActor(t, exec, authority.RankUser)}); err != nil {
		t.Fatal(err)
	}
	adminActor := w.adminOf(t, admin)
	edit := func(addr email.Address) error {
		return w.emailEditor().Handle(t.Context(), command.ChangeUserEmailCommand{TenantID: awTenant, MembershipID: exec.ID(), Email: addr, Actor: adminActor})
	}
	if err := edit(taken.Email()); !errors.Is(err, command.ErrEmailTaken) {
		t.Fatalf("taken address: %v, want ErrEmailTaken", err)
	}
	if err := edit(from.Email()); !errors.Is(err, person.ErrSameEmail) {
		t.Fatalf("the member's own address: %v, want person.ErrSameEmail (422 email_same)", err)
	}
	*w.writes = nil
	exec.PullEvents()
	if err := edit(mustAddr(t, "fixed@example.com")); err != nil {
		t.Fatal(err)
	}
	if len(*w.writes) == 0 || (*w.writes)[0] != "person" {
		t.Fatalf("writes %v: the person row is locked first (ACR-M5)", *w.writes)
	}
	moved := w.ownerOf(t, exec)
	if moved.ID() == from.ID() || moved.Email().String() != "fixed@example.com" {
		t.Fatalf("the membership is %s's (%s), want a new person with the new address", moved.ID(), moved.Email())
	}
	if got := w.got(t, from.ID()); !got.Email().Equal(from.Email()) {
		t.Fatalf("the person left behind has %s, want the old address", got.Email())
	}
	if !w.signsIn(t, exec.ID(), memberPassword) || w.loginOf(t, exec.ID()).stamp == stamp {
		t.Fatal("the login did not move with its password and a new stamp")
	}
	if f, _ := w.families.GetByID(t.Context(), fam); revokeReasonOf(f) != "email_changed" {
		t.Fatalf("family revocation %q, want email_changed", revokeReasonOf(f))
	}
	if _, err := w.requests.GetPendingForPerson(t.Context(), awTenant, from.ID()); !errors.Is(err, emailchange.ErrNotFound) {
		t.Fatalf("the pending request survived a direct edit: %v", err)
	}
	var notified bool
	for _, e := range exec.PullEvents() {
		if ev, ok := e.(membership.MovedToPersonEvent); ok && ev.FromPersonID == from.ID() && ev.ToPersonID == moved.ID() &&
			ev.NewEmail == "fixed@example.com" && ev.By == admin.PersonID() {
			notified = true
		}
	}
	if !notified {
		t.Fatal("MovedToPersonEvent does not name both persons, the new address and the admin")
	}
}

// currentIn makes a person of their own, current (status s) only in company tid, and answers them.
func (w *credWorld) currentIn(t *testing.T, tid tenancy.ID, s membership.Status) *person.Person {
	t.Helper()
	p := personFor(t, w.persons, newTestPersonID())
	w.next++
	if err := w.members.Add(t.Context(), membership.UnmarshalFromDB(membership.Snapshot{ID: memberid.ID(awID(w.next)), PersonID: p.ID(),
		TenantID: tid, Status: s, JoinedAt: testNow})); err != nil {
		t.Fatal(err)
	}
	return p
}

// Fix round 1, I3 (owner (b), 2026-12-10): an email change never moves a member onto a person who
// is current in another company (409 email_taken); a person current nowhere (only Left, or no
// membership at all) is joined. The moved login's session in the company ends with the old person's
// entry for it.
func TestChangeUserEmail_RefusesAnAddressCurrentInAnotherCompany(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	admin := w.member(t, w.admin)
	exec := w.member(t, w.exec)
	personFor(t, w.persons, admin.PersonID())
	from := personFor(t, w.persons, exec.PersonID())
	w.withPassword(t, exec)
	adminActor := w.adminOf(t, admin)
	edit := func(addr email.Address) error {
		return w.emailEditor().Handle(t.Context(), command.ChangeUserEmailCommand{TenantID: awTenant, MembershipID: exec.ID(), Email: addr, Actor: adminActor})
	}
	z := tenancy.ID(awID(8100))
	for _, s := range []membership.Status{membership.StatusActive, membership.StatusInactive} {
		if err := edit(w.currentIn(t, z, s).Email()); !errors.Is(err, command.ErrEmailTaken) {
			t.Fatalf("an address %s in another company: %v, want ErrEmailTaken", s, err)
		}
	}
	if got := w.ownerOf(t, exec); got.ID() != from.ID() {
		t.Fatalf("a refused move moved the membership to %s", got.ID())
	}
	if err := w.persons.UpdateByID(t.Context(), from.ID(), func(p *person.Person) (bool, error) {
		return true, p.StartSession("family-in-aw", person.SessionCompany{TenantID: awTenant.String(), MembershipID: exec.ID().String()}, testNow)
	}); err != nil {
		t.Fatal(err)
	}
	left := w.currentIn(t, z, membership.StatusLeft)
	if err := edit(left.Email()); err != nil {
		t.Fatalf("an address whose person only left another company: %v, want the move", err)
	}
	if got := w.ownerOf(t, exec); got.ID() != left.ID() {
		t.Fatalf("the membership is %s's, want the person current nowhere %s", got.ID(), left.ID())
	}
	if s := w.got(t, from.ID()).SessionIn(awTenant); !s.IsZero() {
		t.Fatalf("the old person keeps session %q in the company the login moved out of", s)
	}
}

// Owner (b), 2026-12-10: when two companies approve the same new address, the second change is
// refused 409 email_taken and its request stays pending (the approver may deny it).
func TestEmailChangeRequests_TheSecondApprovalOfOneAddressIsRefused(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	admin := w.member(t, w.admin)
	exec := w.member(t, w.exec)
	personFor(t, w.persons, admin.PersonID())
	personFor(t, w.persons, exec.PersonID())
	wf := w.workflow()
	id, err := wf.Create.Handle(t.Context(), command.CreateEmailChangeRequestCommand{TenantID: awTenant, MembershipID: exec.ID(),
		NewEmail: mustAddr(t, "shared@example.com"), Reason: "new address", Actor: credActor(t, exec, authority.RankUser)})
	if err != nil {
		t.Fatal(err)
	}
	// Another company approved the same address first: its member's person now holds it.
	first := w.currentIn(t, tenancy.ID(awID(8200)), membership.StatusActive)
	if err := w.persons.UpdateByID(t.Context(), first.ID(), func(p *person.Person) (bool, error) {
		return true, p.ChangeEmail(mustAddr(t, "shared@example.com"), person.EmailChange{By: admin.PersonID()}, testNow)
	}); err != nil {
		t.Fatal(err)
	}
	err = wf.Decide.Handle(t.Context(), command.DecideEmailChangeRequestCommand{TenantID: awTenant, RequestID: id, Approve: true, Actor: w.adminOf(t, admin)})
	if !errors.Is(err, command.ErrEmailTaken) {
		t.Fatalf("the second approval: %v, want ErrEmailTaken", err)
	}
	if r, _ := w.requests.GetByID(t.Context(), awTenant, id); r.State() != emailchange.StatePending {
		t.Fatalf("the refused request is %s, want still pending", r.State())
	}
}

// Fix round 2 (refuse early): a member's request to move onto an address whose person is current
// in another company (Active or switched off) is refused at creation, 409 email_taken, and no
// request is made; a person current nowhere (only Left) is no clash, so the request is made.
func TestEmailChangeRequests_ARequestForAnAddressCurrentElsewhereIsRefusedAtCreation(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	exec := w.member(t, w.exec)
	personFor(t, w.persons, exec.PersonID())
	wf := w.workflow()
	create := func(addr email.Address) (emailchange.ID, error) {
		return wf.Create.Handle(t.Context(), command.CreateEmailChangeRequestCommand{TenantID: awTenant, MembershipID: exec.ID(),
			NewEmail: addr, Reason: "new address", Actor: credActor(t, exec, authority.RankUser)})
	}
	z := tenancy.ID(awID(8300))
	for _, st := range []membership.Status{membership.StatusActive, membership.StatusInactive} {
		if _, err := create(w.currentIn(t, z, st).Email()); !errors.Is(err, command.ErrEmailTaken) {
			t.Fatalf("an address %s in another company: %v, want ErrEmailTaken", st, err)
		}
	}
	if _, err := w.requests.GetPendingForPerson(t.Context(), awTenant, exec.PersonID()); !errors.Is(err, emailchange.ErrNotFound) {
		t.Fatalf("a refused request was made: %v", err)
	}
	if _, err := create(w.currentIn(t, z, membership.StatusLeft).Email()); err != nil {
		t.Fatalf("an address whose person only left elsewhere: %v, want the request made", err)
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
	edit := func(m memberid.ID, a authority.Actor, addr string) error {
		return h.Handle(t.Context(), command.ChangeUserEmailCommand{TenantID: awTenant, MembershipID: m, Email: mustAddr(t, addr), Actor: a})
	}
	if err := edit(exec.ID(), w.hrActor(t, hr), faketest.New(t).Email("hr")); !errors.Is(err, authority.ErrAdminTierOnly) {
		t.Fatalf("HR Manager: %v, want ErrAdminTierOnly", err)
	}
	if err := edit(owner.ID(), w.adminOf(t, admin), faketest.New(t).Email("boss")); !errors.Is(err, authority.ErrCredentialsStaffOnly) {
		t.Fatalf("owner: %v, want ErrCredentialsStaffOnly", err)
	}
	if len(limiter.keys) != 0 {
		t.Fatalf("refusals spent %d attempts", len(limiter.keys))
	}
	if err := edit(exec.ID(), w.adminOf(t, admin), faketest.New(t).Email("one")); err != nil {
		t.Fatal(err)
	}
	var tooMany *signin.TooManyAttemptsError
	if err := edit(exec.ID(), w.adminOf(t, admin), faketest.New(t).Email("two")); !errors.As(err, &tooMany) {
		t.Fatalf("second edit: %v, want signin.TooManyAttemptsError", err)
	}
	staffLimiter := &budget{allow: 0}
	err := w.staffEmailEditorWithin(staffLimiter).Handle(t.Context(), command.ChangePersonEmailCommand{
		PersonID: exec.PersonID(), Email: mustAddr(t, faketest.New(t).Email("three")), Actor: staffActor(t, false, person.ID(awID(9002)))})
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
		NewEmail: mustAddr(t, faketest.New(t).Email("wish")), Reason: "new name", Actor: credActor(t, exec, authority.RankUser)}); err != nil {
		t.Fatal(err)
	}
	*w.writes = nil
	if err := w.staffEmailEditor().Handle(t.Context(), command.ChangePersonEmailCommand{PersonID: exec.PersonID(),
		Email: mustAddr(t, faketest.New(t).Email("staff")), Actor: staffActor(t, false, person.ID(awID(9002)))}); err != nil {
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

	first, err := create(exec, execActor, faketest.New(t).Email("one"))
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
	if queue := w.listDecidable(t, adminActor); len(queue) != 1 || emailchange.ID(queue[0].ID) != second {
		t.Fatalf("admin queue: %v", queue)
	}
	for name, a := range map[string]authority.Actor{"the requester": execActor, "an HR Manager": w.hrActor(t, hr)} {
		if q := w.listDecidable(t, a); len(q) != 0 {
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
	peerReq, err := create(peer, w.adminOf(t, peer), faketest.New(t).Email("peer"))
	if err != nil {
		t.Fatal(err)
	}
	if err := decide(peerReq, adminActor); !errors.Is(err, command.ErrEmailChangeRequestNotFound) {
		t.Fatalf("lateral approve: %v, want not found", err)
	}

	// the owner's own request is LeadKart staff's; the company admin is answered 404 (ACR-M2)
	ownerReq, err := create(owner, credActor(t, owner, authority.RankOwner, tenantAdminEffective()...), faketest.New(t).Email("boss"))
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
	staffer := membership.UnmarshalFromDB(membership.Snapshot{ID: memberid.ID(awID(9003)), PersonID: person.ID(awID(9004)),
		TenantID: tenancy.ID(awID(9000)), Status: membership.StatusActive, JoinedAt: testNow})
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
	if err := create(inactive, mustAddr(t, faketest.New(t).Email("gone")), "reason", credActor(t, inactive, authority.RankUser)); !errors.Is(err, command.ErrCredentialsMemberInactive) {
		t.Fatalf("inactive requester: %v", err)
	}
	r := authority.RankOwner.Int()
	imp, _ := authority.NewActor(authority.ActorInput{MembershipID: exec.ID(), TenantID: awTenant, Rank: &r, IsImpersonation: true})
	if err := create(exec, mustAddr(t, faketest.New(t).Email("x")), "reason", imp); !errors.Is(err, impersonationrefusal.Err) {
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
		NewEmail: mustAddr(t, faketest.New(t).Email("leaving")), Reason: "reason", Actor: credActor(t, exec, authority.RankUser)})
	if err != nil {
		t.Fatal(err)
	}
	deact := command.NewMarkMemberLeftHandler(fakeUoW{}, w.lock, w.members, w.roles, w.personsRepo(), w.logins, testNewStamp, wf.Leavers, awClock)
	if err := deact.Handle(t.Context(), command.MarkMemberLeftCommand{TenantID: awTenant, MembershipID: exec.ID(), Reason: "left", Actor: adminActor}); err != nil {
		t.Fatal(err)
	}
	r, _ := w.requests.GetByID(t.Context(), awTenant, id)
	if r.CancelCause() != emailchange.CancelRequesterLeft {
		t.Fatalf("leaver's request: %s %s, want requester_left", r.State(), r.CancelCause())
	}
	if l := loginOf(t, w.logins, exec.ID()); !l.TemporaryPasswordExpired(testNow) {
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
		NewEmail: mustAddr(t, faketest.New(t).Email("promoted")), Reason: "reason", Actor: w.adminOf(t, admin)})
	if err != nil {
		t.Fatal(err)
	}
	assign := command.NewAssignUserRoleHandler(fakeUoW{}, w.lock, w.members, w.roles, w.personsRepo(), w.logins, testNewStamp, wf.Rerouter, awClock)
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

// wantInitialPassword asserts membership id's login is now plain's hash, issued by by as a
// must-change temporary password living ttl, the person's session in the company (fam; none when
// empty) ended joined_company, and the login's InitialPasswordIssuedEvent naming the membership
// and the issuer.
func wantInitialPassword(t *testing.T, logins *logintest.FakeRepository, id memberid.ID, plain string, ttl time.Duration,
	families *refreshtokentest.FakeRepository, fam refreshtoken.FamilyID, by person.ID,
) {
	t.Helper()
	got := loginOf(t, logins, id)
	if err := argon2.Verify(plain, got.PasswordHash().String()); err != nil {
		t.Fatalf("the joining company's initial password does not sign in: %v", err)
	}
	if !got.MustChangePassword() || !got.TemporaryPasswordExpiresAt().Equal(testNow.Add(ttl)) {
		t.Fatalf("must change %v, expires %v, want true and now + %v", got.MustChangePassword(), got.TemporaryPasswordExpiresAt(), ttl)
	}
	if fam != "" {
		if f, _ := families.GetByID(t.Context(), fam); f == nil || !f.IsRevoked() || f.RevokeReason() != "joined_company" {
			t.Fatalf("the person's session in the company: revoked %v (%s), want revoked joined_company", f != nil && f.IsRevoked(), revokeReasonOf(f))
		}
	}
	var issued bool
	for _, e := range logins.Events {
		if ev, ok := e.(login.InitialPasswordIssuedEvent); ok && ev.Owner.MembershipID == id {
			issued = ev.By == by
		}
	}
	if !issued {
		t.Fatal("no InitialPasswordIssuedEvent naming the membership and the issuer")
	}
}

// Re-review OOS-1, ADR 0079 amendment: registering a company whose owner is an existing person
// gives the new owner membership its own login with the onboarding password; the person's login
// in another company keeps its password.
func TestRegisterTenant_ReturningOwnersLoginIsTheNewCompanys(t *testing.T) {
	t.Parallel()
	deps := b2NewRegisterDeps()
	cmd := b2RegisterCmd(t)
	existing := b2PrebuiltPerson(t, cmd.AdminEmail, person.ID(awID(7101)))
	existing.PullEvents()
	if err := deps.persons.Add(t.Context(), existing); err != nil {
		t.Fatal(err)
	}
	inY := membership.UnmarshalFromDB(membership.Snapshot{ID: memberid.ID(awID(7102)), PersonID: existing.ID(), TenantID: tenancy.ID(awID(7103)),
		Status: membership.StatusActive, JoinedAt: testNow})
	if err := deps.memberships.Add(t.Context(), inY); err != nil {
		t.Fatal(err)
	}
	yBefore := seedPassword(t, deps.logins, inY, "Y-Own-Passw0rd").PasswordHash()
	out, err := b2NewRegisterHandler(deps).WithTemporaryPasswordTTL(3*time.Hour).Handle(t.Context(), cmd)
	if err != nil {
		t.Fatal(err)
	}
	if out.PersonID != existing.ID() {
		t.Fatalf("owner %s, want the existing person", out.PersonID)
	}
	wantInitialPassword(t, deps.logins, out.MembershipID, cmd.AdminPassword, 3*time.Hour, nil, "", "")
	if loginOf(t, deps.logins, inY.ID()).PasswordHash() != yBefore {
		t.Fatal("the registration changed the owner's login in another company")
	}
}

// One person has one pending request across companies; another company's request is named, not leaked.
func TestEmailChangeRequests_AnotherCompanysPendingRequestIsRefused(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	exec := w.member(t, w.exec)
	p := personFor(t, w.persons, exec.PersonID())
	other, err := emailchange.New(emailchange.ID(ids.NewV7().String()), tenancy.ID(awID(8400)), memberid.ID(awID(8401)), p.ID(), p.Email(),
		mustAddr(t, "first@example.com"), "r", emailchange.ApproverCompany, authority.RankUser.Int(), testNow)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.requests.Add(t.Context(), other); err != nil {
		t.Fatal(err)
	}
	_, err = w.workflow().Create.Handle(t.Context(), command.CreateEmailChangeRequestCommand{TenantID: awTenant, MembershipID: exec.ID(),
		NewEmail: mustAddr(t, "second@example.com"), Reason: "r", Actor: credActor(t, exec, authority.RankUser)})
	if !errors.Is(err, command.ErrEmailChangePending) {
		t.Fatalf("got %v, want ErrEmailChangePending", err)
	}
}
