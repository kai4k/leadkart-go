package command_test

import (
	"errors"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/app/argon2"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/authority"
	"github.com/leadkart/leadkart-go/internal/identity/domain/emailchange"
	"github.com/leadkart/leadkart-go/internal/identity/domain/emailchange/emailchangetest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/permission"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person/persontest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken/refreshtokentest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant/tenanttest"
)

// credWorld is the ADR 0078 fixture: the authority world, real person and family fakes,
// and every member's person seeded.
type credWorld struct {
	*authzWorld
	persons  *persontest.FakeRepository
	families *refreshtokentest.FakeRepository
	requests *emailchangetest.FakeRepository
	guard    command.PersonChangeGuard
}

func newCredWorld(t *testing.T) *credWorld {
	t.Helper()
	w := &credWorld{authzWorld: newAuthzWorld(t), persons: persontest.NewFakeRepository(),
		families: refreshtokentest.NewFakeRepository(), requests: emailchangetest.NewFakeRepository()}
	w.guard = command.NewPersonChangeGuard(fakeUoW{}, w.lock, w.members, w.roles, w.persons, awClock)
	return w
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
	return command.NewAdminResetPasswordHandler(w.guard, w.members, w.persons, w.families, tenanttest.NewFakeRepository(), fakeUoW{}, awClock)
}

func (w *credWorld) emailEditor() command.ChangeUserEmailHandler {
	return command.NewChangeUserEmailHandler(w.guard, w.members, w.persons, w.families, w.requests, fakeUoW{}, awClock)
}

func (w *credWorld) workflow() command.EmailChangeRequests {
	return command.NewEmailChangeRequests(w.guard, fakeUoW{}, w.lock, w.members, w.roles, w.persons, w.families, w.requests, awClock)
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
		TenantID: awTenant, MembershipID: exec.ID(), Actor: credActor(t, admin, authority.RankAdmin, tenantAdminEffective()...)})
	if err != nil {
		t.Fatal(err)
	}
	if len(temp) < 16 || !strings.ContainsFunc(temp, unicode.IsUpper) || !strings.ContainsFunc(temp, unicode.IsLower) ||
		!strings.ContainsFunc(temp, unicode.IsDigit) || strings.ContainsAny(temp, "0O1lI") {
		t.Fatalf("temporary password %q does not meet the rules", temp)
	}
	got, _ := w.persons.GetByID(t.Context(), exec.PersonID())
	if got.PasswordHash() == before || !got.MustChangePassword() {
		t.Fatal("the password was not replaced with a forced change")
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
		TenantID: awTenant, MembershipID: exec.ID(), Actor: credActor(t, admin, authority.RankAdmin, tenantAdminEffective()...)})
	if !errors.Is(err, argon2.ErrBusy) {
		t.Fatalf("err = %v, want ErrBusy", err)
	}
	if got := w.got(t, exec.PersonID()); got.PasswordHash() != before || got.MustChangePassword() {
		t.Fatal("the password changed although the gate refused")
	}
}

func TestAdminResetPassword_Refusals(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	owner := w.member(t, w.owner)
	admin := w.member(t, w.admin)
	exec := w.member(t, w.exec)
	inactive := w.memberSnap(t, membership.Snapshot{RoleAssignments: roleIDs(nil), Status: membership.StatusInactive})
	spanning := w.member(t, w.exec)
	for _, m := range []*membership.Membership{owner, admin, exec, inactive, spanning} {
		personFor(t, w.persons, m.PersonID())
	}
	elsewhere := membership.UnmarshalFromDB(membership.Snapshot{ID: membership.ID(awID(8001)), PersonID: spanning.PersonID(),
		TenantID: tenant.ID(awID(8000)), Status: membership.StatusInactive, JoinedAt: testNow})
	if err := w.members.Add(t.Context(), elsewhere); err != nil {
		t.Fatal(err)
	}
	adminActor := credActor(t, admin, authority.RankAdmin, tenantAdminEffective()...)
	reset := func(m membership.ID, a authority.Actor) error {
		_, err := w.resetter().Handle(t.Context(), command.AdminResetPasswordCommand{TenantID: awTenant, MembershipID: m, Actor: a})
		return err
	}
	cases := []struct {
		name string
		err  error
		want error
	}{
		{"the owner: staff only", reset(owner.ID(), adminActor), authority.ErrCredentialsStaffOnly},
		{"themself", reset(admin.ID(), adminActor), authority.ErrSelfTarget},
		{"without users.update", reset(exec.ID(), credActor(t, spanning, authority.RankUser)), authority.ErrNoAuthority},
		{"an inactive member", reset(inactive.ID(), adminActor), command.ErrCredentialsMemberInactive},
		{"a person in another company too", reset(spanning.ID(), adminActor), command.ErrNotAllowedCrossCompany},
		{"no such member", reset(membership.ID(awID(4444)), adminActor), command.ErrUserNotFound},
	}
	for _, c := range cases {
		if !errors.Is(c.err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, c.err, c.want)
		}
	}
	for _, m := range []*membership.Membership{owner, admin, exec, inactive, spanning} {
		if w.got(t, m.PersonID()).MustChangePassword() {
			t.Errorf("a refused reset changed %s", m.ID())
		}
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
	h := w.resetter().WithAttemptLimiter(limiter)
	cmd := command.AdminResetPasswordCommand{TenantID: awTenant, MembershipID: exec.ID(), Actor: credActor(t, admin, authority.RankAdmin, tenantAdminEffective()...)}
	if _, err := h.Handle(t.Context(), cmd); err != nil {
		t.Fatal(err)
	}
	var tooMany *command.TooManyAttemptsError
	if _, err := h.Handle(t.Context(), cmd); !errors.As(err, &tooMany) {
		t.Fatalf("second reset: %v, want TooManyAttemptsError", err)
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
	h := w.resetter()
	if _, err := h.HandlePlatform(t.Context(), command.PlatformResetPasswordCommand{PersonID: owner.PersonID(), Actor: op}); err != nil {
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
	if _, err := h.HandlePlatform(t.Context(), command.PlatformResetPasswordCommand{PersonID: staffer.PersonID(), Actor: op}); !errors.Is(err, authority.ErrInsufficientRank) {
		t.Fatalf("operator on staff: %v, want ErrInsufficientRank", err)
	}
	if _, err := h.HandlePlatform(t.Context(), command.PlatformResetPasswordCommand{PersonID: staffer.PersonID(), Actor: staffActor(t, true, person.ID(awID(9005)))}); err != nil {
		t.Fatalf("super user on staff: %v", err)
	}
	if _, err := h.HandlePlatform(t.Context(), command.PlatformResetPasswordCommand{PersonID: person.ID(awID(9002)), Actor: op}); !errors.Is(err, authority.ErrSelfTarget) {
		t.Fatalf("own person: %v, want ErrSelfTarget", err)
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
	if _, err := w.workflow().Create(t.Context(), command.CreateEmailChangeRequestCommand{TenantID: awTenant, MembershipID: exec.ID(),
		NewEmail: mustAddr(t, "wish@example.com"), Reason: "new name", Actor: credActor(t, exec, authority.RankUser)}); err != nil {
		t.Fatal(err)
	}
	adminActor := credActor(t, admin, authority.RankAdmin, tenantAdminEffective()...)
	edit := func(addr email.Address) error {
		return w.emailEditor().Handle(t.Context(), command.ChangeUserEmailCommand{TenantID: awTenant, MembershipID: exec.ID(), Email: addr, Actor: adminActor})
	}
	if err := edit(taken.Email()); !errors.Is(err, command.ErrEmailTaken) {
		t.Fatalf("taken address: %v, want ErrEmailTaken", err)
	}
	if err := edit(mustAddr(t, "fixed@example.com")); err != nil {
		t.Fatal(err)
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

func TestEmailChangeRequests_CompanyWorkflow(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	owner := w.member(t, w.owner)
	admin := w.member(t, w.admin)
	exec := w.member(t, w.exec)
	for _, m := range []*membership.Membership{owner, admin, exec} {
		personFor(t, w.persons, m.PersonID())
	}
	wf := w.workflow()
	execActor := credActor(t, exec, authority.RankUser)
	adminActor := credActor(t, admin, authority.RankAdmin, tenantAdminEffective()...)
	create := func(m *membership.Membership, a authority.Actor, addr string) (emailchange.ID, error) {
		return wf.Create(t.Context(), command.CreateEmailChangeRequestCommand{TenantID: awTenant, MembershipID: m.ID(), NewEmail: mustAddr(t, addr), Reason: "my new address", Actor: a})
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
	queue, err := wf.ListDecidable(t.Context(), awTenant, adminActor, 50, pagination.Cursor{})
	if err != nil || len(queue.Items) != 1 || queue.Items[0].ID() != second {
		t.Fatalf("admin queue: %v %v", queue.Items, err)
	}
	if q, _ := wf.ListDecidable(t.Context(), awTenant, execActor, 50, pagination.Cursor{}); len(q.Items) != 0 {
		t.Fatal("the requester sees their own request in the approver queue")
	}
	if err := wf.Cancel(t.Context(), awTenant, second, admin.ID()); !errors.Is(err, command.ErrEmailChangeRequestNotFound) {
		t.Fatalf("someone else cancels: %v", err)
	}
	if err := wf.Decide(t.Context(), command.DecideEmailChangeRequestCommand{TenantID: awTenant, RequestID: second, Approve: true, Actor: execActor}); !errors.Is(err, authority.ErrSelfTarget) {
		t.Fatalf("requester approves own: %v", err)
	}
	if err := wf.Decide(t.Context(), command.DecideEmailChangeRequestCommand{TenantID: awTenant, RequestID: second, Approve: true, Actor: adminActor}); err != nil {
		t.Fatal(err)
	}
	if w.got(t, exec.PersonID()).Email().String() != "two@example.com" {
		t.Fatal("approval did not change the email")
	}
	if err := wf.Decide(t.Context(), command.DecideEmailChangeRequestCommand{TenantID: awTenant, RequestID: second, Approve: true, Actor: adminActor}); err == nil {
		t.Fatal("a decided request was decided again")
	}

	// the owner's own request is LeadKart staff's
	ownerReq, err := create(owner, credActor(t, owner, authority.RankOwner, tenantAdminEffective()...), "boss@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := w.requests.GetByID(t.Context(), awTenant, ownerReq); r.Approver() != emailchange.ApproverPlatform {
		t.Fatalf("owner's request approver %s, want platform", r.Approver())
	}
	if err := wf.Decide(t.Context(), command.DecideEmailChangeRequestCommand{TenantID: awTenant, RequestID: ownerReq, Approve: true, Actor: adminActor}); !errors.Is(err, authority.ErrCredentialsStaffOnly) {
		t.Fatalf("admin on the owner's request: %v", err)
	}
	staffQueue, err := wf.ListForStaff(t.Context(), 50, pagination.Cursor{})
	if err != nil || len(staffQueue.Items) != 1 {
		t.Fatalf("staff queue: %v %v", staffQueue.Items, err)
	}
	if err := wf.DecideAsStaff(t.Context(), command.DecideAsStaffCommand{RequestID: ownerReq, DecisionReason: "call us first", Actor: staffActor(t, false, person.ID(awID(9002)))}); err != nil {
		t.Fatal(err)
	}
	if r, _ := w.requests.GetByID(t.Context(), awTenant, ownerReq); r.State() != emailchange.StateDenied || r.DecisionReason() != "call us first" {
		t.Fatalf("staff denial: %s %q", r.State(), r.DecisionReason())
	}
}

func TestEmailChangeRequests_CreateRefusals(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	exec := w.member(t, w.exec)
	other := w.member(t, w.exec)
	p := personFor(t, w.persons, exec.PersonID())
	taken := personFor(t, w.persons, other.PersonID())
	wf := w.workflow()
	create := func(addr email.Address, a authority.Actor) error {
		_, err := wf.Create(t.Context(), command.CreateEmailChangeRequestCommand{TenantID: awTenant, MembershipID: exec.ID(), NewEmail: addr, Reason: "reason", Actor: a})
		return err
	}
	actor := credActor(t, exec, authority.RankUser)
	if err := create(taken.Email(), actor); !errors.Is(err, command.ErrEmailTaken) {
		t.Fatalf("taken: %v", err)
	}
	if err := create(p.Email(), actor); !errors.Is(err, emailchange.ErrSameEmail) {
		t.Fatalf("same: %v", err)
	}
	r := authority.RankOwner.Int()
	imp, _ := authority.NewActor(authority.ActorInput{MembershipID: exec.ID(), TenantID: awTenant, Rank: &r, IsImpersonation: true})
	if err := create(mustAddr(t, "x@example.com"), imp); !errors.Is(err, authority.ErrImpersonationNotAllowed) {
		t.Fatalf("impersonation: %v", err)
	}
}

func TestDeactivateUser_CancelsTheLeaversPendingEmailChangeRequest(t *testing.T) {
	t.Parallel()
	w := newCredWorld(t)
	admin := w.member(t, w.admin)
	exec := w.member(t, w.exec)
	personFor(t, w.persons, admin.PersonID())
	personFor(t, w.persons, exec.PersonID())
	wf := w.workflow()
	id, err := wf.Create(t.Context(), command.CreateEmailChangeRequestCommand{TenantID: awTenant, MembershipID: exec.ID(),
		NewEmail: mustAddr(t, "leaving@example.com"), Reason: "reason", Actor: credActor(t, exec, authority.RankUser)})
	if err != nil {
		t.Fatal(err)
	}
	deact := command.NewDeactivateUserHandler(fakeUoW{}, w.lock, w.members, w.roles, w.persons, awClock).WithEmailChangeRequests(wf)
	if err := deact.Handle(t.Context(), command.DeactivateUserCommand{TenantID: awTenant, MembershipID: exec.ID(), Reason: "left",
		Actor: credActor(t, admin, authority.RankAdmin, tenantAdminEffective()...)}); err != nil {
		t.Fatal(err)
	}
	r, _ := w.requests.GetByID(t.Context(), awTenant, id)
	if r.CancelCause() != emailchange.CancelRequesterLeft {
		t.Fatalf("leaver's request: %s %s, want requester_left", r.State(), r.CancelCause())
	}
}
