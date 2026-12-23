package command_test

import (
	"context"
	"errors"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/argon2"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login/logintest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/passwordpolicy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person/persontest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken/refreshtokentest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/signin"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant/tenanttest"
	"testing"
	"time"
)

// seedPersonRepo returns a fresh persontest fake seeded with p (if non-nil).
func seedPersonRepo(t *testing.T, p *person.Person) *persontest.FakeRepository {
	t.Helper()
	repo := persontest.NewFakeRepository()
	if p != nil {
		if err := repo.Add(t.Context(), p); err != nil {
			t.Fatalf("seedPersonRepo: Add: %v", err)
		}
	}
	return repo
}

// newTestPerson is Alice, a person with no company yet (a password is a membership's login's,
// ADR 0079 amendment: seed one with seedPassword).
func newTestPerson(t *testing.T) *person.Person {
	t.Helper()
	addr, err := email.New("alice@example.test")
	if err != nil {
		t.Fatalf("email.New: %v", err)
	}
	pid := person.ID("p-test-123")
	p, err := person.New(pid, addr, "Alice", "Test", testNow)
	if err != nil {
		t.Fatalf("person.New: %v", err)
	}
	return p
}

// passwordMember is Alice, a member of one company whose login holds a password, over fakes.
type passwordMember struct {
	p        *person.Person
	m        *membership.Membership
	persons  *persontest.FakeRepository
	logins   *logintest.FakeRepository
	families *refreshtokentest.FakeRepository
}

// newPasswordMember is Alice in the company 1111… with plain as her password there.
func newPasswordMember(t *testing.T, plain string) passwordMember {
	t.Helper()
	p := newTestPerson(t)
	w := passwordMember{p: p, persons: seedPersonRepo(t, p), logins: logintest.NewFakeRepository(), families: refreshtokentest.NewFakeRepository()}
	w.m = w.join(t, tenancy.ID("11111111-1111-1111-1111-111111111111"), plain)
	return w
}

// join makes Alice a member of tid too, with plain as her password there.
func (w passwordMember) join(t *testing.T, tid tenancy.ID, plain string) *membership.Membership {
	t.Helper()
	m, err := membership.New(memberid.ID(ids.NewV7().String()), w.p.ID(), tid, memberid.ID(""), testNow)
	if err != nil {
		t.Fatalf("membership.New: %v", err)
	}
	seedPassword(t, w.logins, m, plain)
	return m
}

// handler is the change-password handler over w's fakes.
func (w passwordMember) handler(tenants tenant.Repository, checker passwordpolicy.Checker, attempts command.AttemptLimiter, now time.Time) command.ChangePasswordHandler {
	return command.NewChangePasswordHandler(w.persons, w.logins, w.families, tenants, fakeUoW{}, checker, attempts, func() time.Time { return now }, testNewStamp)
}

// plainHandler is handler with no tenant, no breach list, no budget, at testNow.
func (w passwordMember) plainHandler() command.ChangePasswordHandler {
	return w.handler(tenanttest.NewFakeRepository(), passwordpolicy.Noop{}, unlimitedAttempts{}, testNow)
}

// change is Alice's change from current to next, signed in to her first company.
func (w passwordMember) change(current, next string) command.ChangePasswordCommand {
	return command.ChangePasswordCommand{PersonID: w.p.ID(), TenantID: w.m.TenantID(), MembershipID: w.m.ID(), CurrentPassword: current, NewPassword: next}
}

// hash is the stored hash of Alice's login in her first company.
func (w passwordMember) hash(t *testing.T) person.PasswordHash {
	t.Helper()
	return loginOf(t, w.logins, w.m.ID()).PasswordHash()
}

func TestChangePassword_Succeeds(t *testing.T) {
	t.Parallel()
	currentPlain := "correct horse battery staple"
	w := newPasswordMember(t, currentPlain)

	if err := w.plainHandler().Handle(t.Context(), w.change(currentPlain, "Tr0ub4dor&3-newly-strong-passphrase!")); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	// State-based assertion: the persisted login carries the new hash.
	got := w.hash(t)
	if vErr := argon2.Verify("Tr0ub4dor&3-newly-strong-passphrase!", got.String()); vErr != nil {
		t.Errorf("verify new password: %v", vErr)
	}
	if vErr := argon2.Verify(currentPlain, got.String()); vErr == nil {
		t.Error("verify OLD password against new hash unexpectedly succeeded")
	}
}

// ADR 0079 amendment, goal 6: the member's own change touches the login of the company they are
// signed in to only. Their login in another company keeps its password and stamp, and their
// sessions there survive; the sessions of this company end.
func TestChangePassword_TouchesTheCurrentCompanysLoginOnly(t *testing.T) {
	t.Parallel()
	const plain = "correct horse battery staple"
	w := newPasswordMember(t, plain)
	other := w.join(t, tenancy.ID("22222222-2222-2222-2222-222222222222"), plain)
	before := loginOf(t, w.logins, other.ID())
	here := seedFamilyIn(t, w.families, w.p.ID(), w.m.TenantID())
	there := seedFamilyIn(t, w.families, w.p.ID(), other.TenantID())

	if err := w.plainHandler().Handle(t.Context(), w.change(plain, "Tr0ub4dor&3-newly-strong-passphrase!")); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	after := loginOf(t, w.logins, other.ID())
	if after.PasswordHash() != before.PasswordHash() || after.SecurityStamp() != before.SecurityStamp() {
		t.Fatal("the change reached the login of the other company")
	}
	if f, _ := w.families.GetByID(t.Context(), here); f == nil || f.RevokeReason() != "password_changed" {
		t.Fatalf("this company's session: %q, want revoked password_changed", revokeReasonOf(f))
	}
	if f, _ := w.families.GetByID(t.Context(), there); f == nil || f.IsRevoked() {
		t.Fatal("the other company's session ended")
	}
}

func TestChangePassword_RejectsIncorrectCurrentPassword(t *testing.T) {
	t.Parallel()
	w := newPasswordMember(t, "real-current-pw")
	originalHash := w.hash(t)

	err := w.plainHandler().Handle(t.Context(), w.change("wrong-current-pw", "Anything-Stronger-Than-Floor-9!"))
	if !errors.Is(err, command.ErrIncorrectCurrentPassword) {
		t.Fatalf("err = %v, want ErrIncorrectCurrentPassword", err)
	}
	// State-based assertion: hash unchanged on rejection.
	if w.hash(t) != originalHash {
		t.Error("password hash should not change on wrong current password")
	}
}

func TestChangePassword_PersonNotFound_ReturnsIncorrectCurrentPassword(t *testing.T) {
	// "no such person" collapses to "wrong password" to defeat ID-enumeration.
	t.Parallel()
	repo := seedPersonRepo(t, nil) // no Person seeded
	h := command.NewChangePasswordHandler(repo, logintest.NewFakeRepository(), refreshtokentest.NewFakeRepository(), tenanttest.NewFakeRepository(), fakeUoW{}, passwordpolicy.Noop{}, unlimitedAttempts{}, func() time.Time { return testNow }, testNewStamp)

	err := h.Handle(t.Context(), command.ChangePasswordCommand{
		PersonID:        person.ID("p-does-not-exist"),
		CurrentPassword: "anything",
		NewPassword:     "anything-else",
	})
	if !errors.Is(err, command.ErrIncorrectCurrentPassword) {
		t.Fatalf("err = %v, want ErrIncorrectCurrentPassword", err)
	}
}

// A membership that is not the caller's (another person's login, or none) answers the wrong
// password: the token's membership is the only login a change may touch.
func TestChangePassword_AnotherPersonsLogin_ReturnsIncorrectCurrentPassword(t *testing.T) {
	t.Parallel()
	const plain = "real-current-pw"
	w := newPasswordMember(t, plain)
	stranger, err := membership.New(memberid.ID(ids.NewV7().String()), person.ID("p-someone-else"), w.m.TenantID(), memberid.ID(""), testNow)
	if err != nil {
		t.Fatal(err)
	}
	seedPassword(t, w.logins, stranger, plain)
	for name, id := range map[string]memberid.ID{"another person's": stranger.ID(), "none": ""} {
		cmd := w.change(plain, "Anything-Stronger-Than-Floor-9!")
		cmd.MembershipID = id
		if err := w.plainHandler().Handle(t.Context(), cmd); !errors.Is(err, command.ErrIncorrectCurrentPassword) {
			t.Errorf("%s: %v, want ErrIncorrectCurrentPassword", name, err)
		}
	}
}

// breachedPassword is a checker that reports exactly one password as breached (the adapters package imports this one).
type breachedPassword string

func (b breachedPassword) IsBreached(_ context.Context, plaintext string) (bool, error) {
	return plaintext == string(b), nil
}

func TestChangePassword_RejectsBreachedPassword(t *testing.T) {
	t.Parallel()
	currentPlain := "real-current-pw"
	w := newPasswordMember(t, currentPlain)
	originalHash := w.hash(t)
	// Offline list — "password" is in defaultBreachedSet. The tenant's policy is
	// length-only (8), so the password reaches the breach check.
	tenants, _ := lenientTenantRepo(t)
	h := w.handler(tenants, breachedPassword("password"), unlimitedAttempts{}, testNow)

	if err := h.Handle(t.Context(), w.change(currentPlain, "password")); !errors.Is(err, command.ErrPasswordBreached) {
		t.Fatalf("err = %v, want ErrPasswordBreached", err)
	}
	if w.hash(t) != originalHash {
		t.Error("breached password must not change hash")
	}
}

func TestChangePassword_RejectsSameAsCurrent(t *testing.T) {
	t.Parallel()
	plain := "Exact-Same-Passphrase-9!"
	w := newPasswordMember(t, plain)
	originalHash := w.hash(t)

	if err := w.plainHandler().Handle(t.Context(), w.change(plain, plain)); !errors.Is(err, command.ErrPasswordSameAsCurrent) {
		t.Fatalf("err = %v, want ErrPasswordSameAsCurrent", err)
	}
	if w.hash(t) != originalHash {
		t.Error("same-as-current must not change hash")
	}
}

func TestChangePassword_SuspendedPerson_ReturnsIncorrectCurrentPassword(t *testing.T) {
	// Globally suspended Persons surface as "incorrect current password", not
	// "suspended", to avoid leaking account state.
	t.Parallel()
	currentPlain := "irrelevant"
	w := newPasswordMember(t, currentPlain)
	if err := w.persons.UpdateByID(t.Context(), w.p.ID(), func(p *person.Person) (bool, error) {
		return true, p.GloballySuspend("test reason", testNow)
	}); err != nil {
		t.Fatalf("GloballySuspend: %v", err)
	}

	if err := w.plainHandler().Handle(t.Context(), w.change(currentPlain, "anything-stronger")); !errors.Is(err, command.ErrIncorrectCurrentPassword) {
		t.Fatalf("err = %v, want ErrIncorrectCurrentPassword", err)
	}
}

func TestChangePassword_RejectsZeroPersonID(t *testing.T) {
	t.Parallel()
	repo := seedPersonRepo(t, nil)
	h := command.NewChangePasswordHandler(repo, logintest.NewFakeRepository(), refreshtokentest.NewFakeRepository(), tenanttest.NewFakeRepository(), fakeUoW{}, passwordpolicy.Noop{}, unlimitedAttempts{}, func() time.Time { return testNow }, testNewStamp)

	err := h.Handle(t.Context(), command.ChangePasswordCommand{
		PersonID:        person.ID(""),
		CurrentPassword: "x",
		NewPassword:     "y",
	})
	if !errors.Is(err, command.ErrPersonIDRequired) {
		t.Fatalf("err = %v, want ErrPersonIDRequired", err)
	}
}

func TestChangePassword_RejectsEmptyNewPassword(t *testing.T) {
	t.Parallel()
	w := newPasswordMember(t, "real-current-pw")
	if err := w.plainHandler().Handle(t.Context(), w.change("real-current-pw", "")); !errors.Is(err, command.ErrNewPasswordRequired) {
		t.Fatalf("err = %v, want ErrNewPasswordRequired", err)
	}
}

func TestNewChangePasswordHandler_PanicsOnNilDeps(t *testing.T) {
	t.Parallel()
	t.Run("nil persons", func(t *testing.T) {
		t.Parallel()
		defer func() {
			if r := recover(); r == nil {
				t.Error("expected panic on nil persons repo")
			}
		}()
		_ = command.NewChangePasswordHandler(nil, logintest.NewFakeRepository(), refreshtokentest.NewFakeRepository(), tenanttest.NewFakeRepository(), fakeUoW{}, passwordpolicy.Noop{}, unlimitedAttempts{}, func() time.Time { return testNow }, testNewStamp) // arch-test:ignore-err - test fixture setup
	})
	t.Run("nil families", func(t *testing.T) {
		t.Parallel()
		defer func() {
			if r := recover(); r == nil {
				t.Error("expected panic on nil families repo")
			}
		}()
		_ = command.NewChangePasswordHandler(persontest.NewFakeRepository(), logintest.NewFakeRepository(), nil, tenanttest.NewFakeRepository(), fakeUoW{}, passwordpolicy.Noop{}, unlimitedAttempts{}, func() time.Time { return testNow }, testNewStamp) // arch-test:ignore-err - test fixture setup
	})
	t.Run("nil unit of work", func(t *testing.T) {
		t.Parallel()
		defer func() {
			if r := recover(); r == nil {
				t.Error("expected panic on nil unit of work")
			}
		}()
		_ = command.NewChangePasswordHandler(persontest.NewFakeRepository(), logintest.NewFakeRepository(), refreshtokentest.NewFakeRepository(), tenanttest.NewFakeRepository(), nil, passwordpolicy.Noop{}, unlimitedAttempts{}, func() time.Time { return testNow }, testNewStamp) // arch-test:ignore-err - test fixture setup
	})
	t.Run("nil breach checker", func(t *testing.T) {
		t.Parallel()
		defer func() {
			if r := recover(); r == nil {
				t.Error("expected panic on nil breach checker")
			}
		}()
		_ = command.NewChangePasswordHandler(persontest.NewFakeRepository(), logintest.NewFakeRepository(), refreshtokentest.NewFakeRepository(), tenanttest.NewFakeRepository(), fakeUoW{}, nil, unlimitedAttempts{}, func() time.Time { return testNow }, testNewStamp) // arch-test:ignore-err - test fixture setup
	})
}

// spyAttempts is a budget of n attempts per key that records every key it was
// asked about.
type spyAttempts struct {
	left int
	keys []string
}

func (s *spyAttempts) Allow(key string) (bool, time.Duration) {
	s.keys = append(s.keys, key)
	if s.left <= 0 {
		return false, 12*time.Second + 300*time.Millisecond
	}
	s.left--
	return true, 0
}

// The current password is checked at most as often as the person's budget allows;
// a refused attempt does no password work at all and changes nothing.
func TestChangePassword_PerPersonAttemptBudget(t *testing.T) {
	t.Parallel()
	w := newPasswordMember(t, "real-current-pw")
	originalHash := w.hash(t)
	budget := &spyAttempts{left: 2}
	h := w.handler(tenanttest.NewFakeRepository(), passwordpolicy.Noop{}, budget, testNow)
	guess := func() error {
		return h.Handle(t.Context(), w.change("wrong-guess", "A-New-Strong-Passphrase-1"))
	}
	for i := range 2 {
		if err := guess(); !errors.Is(err, command.ErrIncorrectCurrentPassword) {
			t.Fatalf("attempt %d: %v, want the ordinary wrong-password answer", i+1, err)
		}
	}
	err := guess()
	var tooMany *signin.TooManyAttemptsError
	if !errors.As(err, &tooMany) || tooMany.RetryAfter != 12*time.Second+300*time.Millisecond {
		t.Fatalf("third attempt: %v, want signin.TooManyAttemptsError carrying the wait", err)
	}
	for _, k := range budget.keys {
		if k != w.p.ID().String() {
			t.Fatalf("budget keyed by %q, want the person id", k)
		}
	}
	if w.hash(t) != originalHash {
		t.Error("a refused attempt changed the hash")
	}
}

// Re-review 2 RR2-M7: a temporary password past its lifetime is not changed from a session
// that signed in with it (the session cannot outlive it): the right password answers
// ErrTemporaryPasswordExpired and nothing changes.
func TestChangePassword_RefusesAnExpiredTemporaryPassword(t *testing.T) {
	t.Parallel()
	const temp = "Temporary-Pass-42x"
	w := newPasswordMember(t, "unused-own-password")
	seedTemporaryPassword(t, w.logins, w.m, temp, testNow.Add(time.Hour))
	hash := w.hash(t)
	h := w.handler(tenanttest.NewFakeRepository(), passwordpolicy.Noop{}, unlimitedAttempts{}, testNow.Add(time.Hour))
	if err := h.Handle(t.Context(), w.change(temp, "A-New-Strong-Passphrase-1")); !errors.Is(err, command.ErrTemporaryPasswordExpired) {
		t.Fatalf("err = %v, want ErrTemporaryPasswordExpired", err)
	}
	if got := loginOf(t, w.logins, w.m.ID()); got.PasswordHash() != hash || !got.MustChangePassword() {
		t.Fatal("the expired temporary password was changed")
	}
}

// An invalid command spends no attempt (it never reaches the password check).
func TestChangePassword_InvalidCommandsSpendNoAttempt(t *testing.T) {
	t.Parallel()
	w := newPasswordMember(t, "x")
	budget := &spyAttempts{left: 5}
	h := w.handler(tenanttest.NewFakeRepository(), passwordpolicy.Noop{}, budget, testNow)
	if err := h.Handle(t.Context(), w.change("x", "")); !errors.Is(err, command.ErrNewPasswordRequired) {
		t.Fatalf("err = %v", err)
	}
	if len(budget.keys) != 0 {
		t.Fatalf("budget consulted for a command that never checks a password: %v", budget.keys)
	}
}

// lenientTenantRepo seeds one tenant whose policy is length-only (8), and returns
// the repository and the tenant's id.
func lenientTenantRepo(t *testing.T) (*tenanttest.FakeRepository, tenancy.ID) {
	t.Helper()
	repo := defaultTenantRepo(t)
	id := tenancy.ID("11111111-1111-1111-1111-111111111111")
	policy, err := tenant.NewPasswordPolicy(8, false, false, false, false, 5, 15)
	if err != nil {
		t.Fatalf("NewPasswordPolicy: %v", err)
	}
	if err := repo.UpdateByID(t.Context(), id, func(tn *tenant.Tenant) (bool, error) {
		return true, tn.UpdateSettings(tenant.NewSettings(policy), testNow)
	}); err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}
	return repo, id
}

// A budget that was never wired refuses (re-review 5 M1): nil never means unlimited, whatever
// shape a handler was built in.
func TestSpendAttempt_ANilBudgetRefuses(t *testing.T) {
	t.Parallel()
	err := command.SpendAttempt(nil, "any-key")
	if err == nil {
		t.Fatal("a nil budget let the attempt through: a missing limiter is an unlimited route")
	}
	var tooMany *signin.TooManyAttemptsError
	if errors.As(err, &tooMany) {
		t.Fatalf("a missing budget is a wiring fault, not a client's 429: %v", err)
	}
}
