// login_company_choice_test.go — ADR 0079 and its amendment (2026-12-09): a login is (company,
// email). A password that matches the login of more than one company the person may sign in to
// answers a company choice listing only those (no session); the choice opens the session in the
// company chosen; a refresh stays in its family's company.

package command_test

import (
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/app/argon2"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/refreshmint"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/signin"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

const choicePassword = "two-companies-pw"

// twoCompanies is a person Active in two companies of the login rig, "Zeta Pharma" (A) and
// "alpha labs" (B), so by name B is listed first, with choicePassword as the password of both
// logins.
type twoCompanies struct {
	rig    wiredLoginRig
	person *person.Person
	a, b   *tenant.Tenant
	mA, mB *membership.Membership
}

func newTwoCompanies(t *testing.T) twoCompanies {
	t.Helper()
	rig := newLoginRig(t)
	p := newTestPerson(t)
	a, b := newTenantWithSlug(t, "zeta"), newTenantWithSlug(t, "alpha")
	for _, tn := range []*tenant.Tenant{a, b} {
		if err := rig.tenants.Add(t.Context(), tn); err != nil {
			t.Fatalf("tenants.Add: %v", err)
		}
	}
	mA, mB := activeMembership(t, p, a), activeMembership(t, p, b)
	seedLoginCandidate(t, rig, p, mA, choicePassword)
	if err := rig.memberships.Add(t.Context(), mB); err != nil {
		t.Fatalf("a second Active membership: %v", err)
	}
	seedPassword(t, rig.logins, mB, choicePassword)
	rig.router.more = map[email.Address][]*membership.Membership{p.Email(): {mB}}
	rig.router.names = map[tenant.ID]string{a.ID(): "Zeta Pharma", b.ID(): "alpha labs"}
	return twoCompanies{rig: rig, person: p, a: a, b: b, mA: mA, mB: mB}
}

// fingerprint is the stamp of a choice offering ms: the fingerprint of their logins' stamps now.
func (w twoCompanies) fingerprint(t *testing.T, ms ...*membership.Membership) string {
	t.Helper()
	proofs := make([]refreshtoken.Proof, len(ms))
	for i, m := range ms {
		proofs[i] = refreshtoken.Proof{MembershipID: m.ID().String(), Stamp: loginOf(t, w.rig.logins, m.ID()).SecurityStamp().String()}
	}
	return signin.Fingerprint(proofs)
}

// join makes the person a member of one more company, named name, with password as its login's.
func (w twoCompanies) join(t *testing.T, slug, name, password string) (*tenant.Tenant, *membership.Membership) {
	t.Helper()
	tn := newTenantWithSlug(t, slug)
	if err := w.rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatalf("tenants.Add: %v", err)
	}
	m := activeMembership(t, w.person, tn)
	if err := w.rig.memberships.Add(t.Context(), m); err != nil {
		t.Fatalf("memberships.Add: %v", err)
	}
	seedPassword(t, w.rig.logins, m, password)
	w.rig.router.more[w.person.Email()] = append(w.rig.router.more[w.person.Email()], m)
	w.rig.router.names[tn.ID()] = name
	return tn, m
}

// setPassword makes password the person's own password on m's login, set now (inside the
// lockout window).
func (w twoCompanies) setPassword(t *testing.T, m *membership.Membership, password string) {
	t.Helper()
	w.setPasswordAt(t, m, password, testNow)
}

// setPasswordAt makes password the person's own password on m's login, set at at.
func (w twoCompanies) setPasswordAt(t *testing.T, m *membership.Membership, password string, at time.Time) {
	t.Helper()
	if err := w.rig.logins.UpdateByID(t.Context(), login.OwnerOf(m), func(l *login.Login) (bool, error) {
		return true, l.ChangePassword(hashOf(t, password), at)
	}); err != nil {
		t.Fatal(err)
	}
}

// settled is a time before the lockout window of an attempt at testNow: a password set then is
// settled, and its acceptance undoes the attempt elsewhere (fix round 3, N1).
var settled = testNow.Add(-2 * person.LockoutWindow)

func (w twoCompanies) login(t *testing.T, password string) (command.LoginResult, error) {
	t.Helper()
	return w.rig.handler.Handle(t.Context(), command.LoginCommand{Email: w.person.Email(), Password: password, DeviceLabel: "laptop"})
}

// choice signs in with the right password and answers the company choice.
func (w twoCompanies) choice(t *testing.T) command.CompanyChoice {
	t.Helper()
	_, err := w.login(t, choicePassword)
	var required *command.CompanyChoiceRequiredError
	if !errors.As(err, &required) {
		t.Fatalf("login of a person in two companies: %v, want CompanyChoiceRequiredError", err)
	}
	return required.Choice
}

func (w twoCompanies) chooser() command.ChooseCompanyHandler {
	return w.rig.handler.NewChooseCompany(unlimitedAttempts{})
}

func (w twoCompanies) activeFamilies(t *testing.T) []*refreshtoken.Family {
	t.Helper()
	fams, err := w.rig.families.ListActiveForPerson(t.Context(), w.person.ID())
	if err != nil {
		t.Fatalf("ListActiveForPerson: %v", err)
	}
	return fams
}

func TestLogin_TwoCompaniesAnswersAChoice(t *testing.T) {
	t.Parallel()
	w := newTwoCompanies(t)
	if _, err := w.login(t, "wrong-password"); !errors.Is(err, command.ErrInvalidCredentials) {
		t.Fatalf("a wrong password first: %v", err)
	}

	choice := w.choice(t)

	if len(choice.Companies) != 2 || choice.Companies[0].MembershipID != w.mB.ID() || choice.Companies[1].MembershipID != w.mA.ID() {
		t.Fatalf("companies %+v, want alpha labs (B) then Zeta Pharma (A)", choice.Companies)
	}
	if choice.Companies[0].DisplayName != "alpha labs" || choice.Companies[0].TenantID != w.b.ID() {
		t.Fatalf("first company %+v, want alpha labs in B", choice.Companies[0])
	}
	if !choice.ExpiresAt.Equal(testNow.Add(5 * time.Minute)) {
		t.Fatalf("expires %v, want five minutes from now", choice.ExpiresAt)
	}
	claims, err := w.rig.issuer.VerifyCompanyChoice(choice.Token)
	if err != nil {
		t.Fatalf("the choice token: %v", err)
	}
	if claims.Subject != w.person.ID().String() || claims.Stamp != w.fingerprint(t, w.mA, w.mB) || len(claims.Offered) != 2 {
		t.Fatalf("choice claims sub %q stamp %q offered %v", claims.Subject, claims.Stamp, claims.Offered)
	}
	if fams := w.activeFamilies(t); len(fams) != 0 {
		t.Fatalf("%d sessions opened, want none until the choice", len(fams))
	}
	stored, err := w.rig.persons.GetByID(t.Context(), w.person.ID())
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []*membership.Membership{w.mA, w.mB} {
		if n := loginOf(t, w.rig.logins, m.ID()).FailedLoginCount(); n != 0 {
			t.Fatalf("failed count %d on %s after the right password, want the offered logins cleared", n, m.ID())
		}
	}
	if onlySession(t, stored) != "" {
		t.Fatalf("current session %q, want none", onlySession(t, stored))
	}
}

// ADR 0079 amendment, goal 1: the choice lists only the companies whose login the password
// matched; a company where the same email has another password is never named.
func TestLogin_ChoiceListsOnlyTheCompaniesThePasswordMatched(t *testing.T) {
	t.Parallel()
	w := newTwoCompanies(t)
	_, other := w.join(t, "gamma", "Gamma Labs", "gamma-own-password")

	choice := w.choice(t)
	if len(choice.Companies) != 2 || choice.Companies[0].MembershipID != w.mB.ID() || choice.Companies[1].MembershipID != w.mA.ID() {
		t.Fatalf("companies %+v, want B and A only", choice.Companies)
	}
	claims, err := w.rig.issuer.VerifyCompanyChoice(choice.Token)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range claims.Offered {
		if id == other.ID().String() {
			t.Fatal("the choice token offers the company whose password did not match")
		}
	}
	if _, err := w.chooser().Handle(t.Context(), command.ChooseCompanyCommand{Token: choice.Token, MembershipID: other.ID(), DeviceLabel: "laptop"}); !errors.Is(err, command.ErrCompanyNotOffered) {
		t.Fatalf("choose the unmatched company: %v, want ErrCompanyNotOffered", err)
	}
}

// ADR 0079 amendment, goal 1: an email in X and Y whose password matches only X's login signs in
// to X at once (no choice), and the session proves X alone: Y is never offered to switch to.
func TestLogin_PasswordOfOneCompanySignsInThereOnly(t *testing.T) {
	t.Parallel()
	w := newTwoCompanies(t)
	w.setPassword(t, w.mB, "b-own-password")

	res, err := w.login(t, choicePassword)
	if err != nil {
		t.Fatalf("login with A's password: %v", err)
	}
	if res.TenantID != w.a.ID() || res.MembershipID != w.mA.ID() {
		t.Fatalf("session in %s, want A", res.TenantID)
	}
	fams := w.activeFamilies(t)
	if len(fams) != 1 || !fams[0].Proves(w.mA.ID().String(), loginOf(t, w.rig.logins, w.mA.ID()).SecurityStamp().String()) {
		t.Fatal("the session does not prove A")
	}
	if fams[0].Proves(w.mB.ID().String(), loginOf(t, w.rig.logins, w.mB.ID()).SecurityStamp().String()) || len(fams[0].Proven()) != 1 {
		t.Fatalf("the session proves %v, want A alone", fams[0].Proven())
	}
	if _, err := w.switcher().Handle(t.Context(), w.switchCmd(t, res, w.mB.ID())); !errors.Is(err, command.ErrCompanyNotYours) {
		t.Fatalf("switch to B, whose password was not proved: %v, want ErrCompanyNotYours", err)
	}

	res, err = w.login(t, "b-own-password")
	if err != nil || res.TenantID != w.b.ID() {
		t.Fatalf("login with B's password: %v in %s, want B", err, res.TenantID)
	}
}

// ADR 0079 amendment and review M7: no Active login matched but a switched-off one did:
// membership_switched_off. A login accepted the password, so the attempt counts nowhere (fix round
// 2): not on B's, whose password it is, nor on A's; the Active company's own password still signs
// in there.
func TestLogin_OnlyASwitchedOffLoginMatched(t *testing.T) {
	t.Parallel()
	w := newTwoCompanies(t)
	w.setPasswordAt(t, w.mB, "b-own-password", settled)
	w.switchOff(t, w.b, w.mB)

	if _, err := w.login(t, "b-own-password"); !errors.Is(err, command.ErrMembershipSwitchedOff) {
		t.Fatalf("B's password: %v, want ErrMembershipSwitchedOff", err)
	}
	if n := loginOf(t, w.rig.logins, w.mB.ID()).FailedLoginCount(); n != 0 {
		t.Fatalf("failed count %d on B, want the attempt not counted", n)
	}
	if n := loginOf(t, w.rig.logins, w.mA.ID()).FailedLoginCount(); n != 0 {
		t.Fatalf("failed count %d on A, want nothing counted: B's login accepted the password", n)
	}
	if res, err := w.login(t, choicePassword); err != nil || res.TenantID != w.a.ID() {
		t.Fatalf("A's password: %v in %s, want A", err, res.TenantID)
	}
}

// switchOff switches m's membership off (the person stays current there).
func (w twoCompanies) switchOff(t *testing.T, tn *tenant.Tenant, m *membership.Membership) {
	t.Helper()
	if err := w.rig.memberships.UpdateByID(t.Context(), tn.ID(), m.ID(), func(m *membership.Membership) (bool, error) {
		return true, m.SwitchOff("on leave", testNow)
	}); err != nil {
		t.Fatal(err)
	}
}

// Fix round 4, R3-4: the switched-off answer re-checks the hash like the session step. B's
// password moves while this attempt verifies it (a reset commits between the verify and the
// settle): the answer is the wrong-password refusal, never membership_switched_off.
func TestLogin_ASwitchedOffLoginWhosePasswordMovedMidVerifyIsAWrongPassword(t *testing.T) {
	t.Parallel()
	w := newTwoCompanies(t)
	w.setPasswordAt(t, w.mB, "b-own-password", settled)
	w.switchOff(t, w.b, w.mB)
	oldHash := loginOf(t, w.rig.logins, w.mB.ID()).PasswordHash().String()

	var moved atomic.Bool
	h := w.rig.handler.WithPasswordVerifier(func(password, encoded string) error {
		verr := argon2.Verify(password, encoded)
		if verr == nil && encoded == oldHash && moved.CompareAndSwap(false, true) {
			w.setPasswordAt(t, w.mB, "b-reset-password", settled)
		}
		return verr
	})
	_, err := h.Handle(t.Context(), command.LoginCommand{Email: w.person.Email(), Password: "b-own-password", DeviceLabel: "laptop"})
	if !errors.Is(err, command.ErrInvalidCredentials) {
		t.Fatalf("B's old password after B's reset: %v, want ErrInvalidCredentials", err)
	}
}

// Fix round 3, N1 (and fix round 4, R3-5), the switched-off variant: A's membership is switched
// off; whoever controls A's password cycles it through guesses and signs in with each. A accepts
// every one (the switched-off answer), yet each was really verified against B's hash, so each
// counts on B; the tenth locks B, and B's company gets one lock event.
func TestLogin_CyclingASwitchedOffCompanysPasswordThroughGuessesLocksAnother(t *testing.T) {
	t.Parallel()
	w := newTwoCompanies(t)
	w.setPasswordAt(t, w.mB, "b-own-password", settled)
	w.switchOff(t, w.a, w.mA)
	for i := range person.MaxFailedLogins {
		guess := fmt.Sprintf("guess-for-b-%02d", i)
		w.setPassword(t, w.mA, guess)
		if _, err := w.login(t, guess); !errors.Is(err, command.ErrMembershipSwitchedOff) {
			t.Fatalf("guess %d through switched-off A: %v, want ErrMembershipSwitchedOff", i+1, err)
		}
	}
	b := loginOf(t, w.rig.logins, w.mB.ID())
	if b.FailedLoginCount() != person.MaxFailedLogins || !b.IsLocked(testNow) {
		t.Fatalf("B after %d guesses through A: count %d locked %v, want locked", person.MaxFailedLogins, b.FailedLoginCount(), b.IsLocked(testNow))
	}
	if n := lockEventsOf(w.rig.logins.Events, w.mB.ID()); n != 1 {
		t.Fatalf("%d lock events for B, want 1", n)
	}
}

// ADR 0079 amendment fix round 1 (C1): a wrong password counts against each current login it
// was tried on, so wrong passwords for the email lock every login, and the right password of
// every company is refused until its lock ends.
func TestLogin_WrongPasswordsLockEveryLoginTheyWereTriedOn(t *testing.T) {
	t.Parallel()
	w := newTwoCompanies(t)
	w.setPassword(t, w.mB, "b-own-password")
	for range person.MaxFailedLogins {
		if _, err := w.login(t, "wrong-everywhere"); err == nil {
			t.Fatal("a wrong password signed in")
		}
	}
	for _, password := range []string{choicePassword, "b-own-password"} {
		if _, err := w.login(t, password); !errors.Is(err, command.ErrAccountLocked) {
			t.Fatalf("the right password of a company while locked: %v, want ErrAccountLocked", err)
		}
	}
	if fams := w.activeFamilies(t); len(fams) != 0 {
		t.Fatalf("%d sessions, want none", len(fams))
	}
}

// ADR 0079 amendment fix rounds 1 (C1) and 2: the counter is the login's. Nine wrong guesses aimed
// at company B (Z) match nothing and count on both logins; a right sign-in at A (X) clears A's
// count only and counts nothing against B, so B stays at nine: a success in one company never
// resets another company's lockout, and the next wrong guess locks B. B's own password then opens
// nothing.
func TestLogin_ASignInAtOneCompanyNeverClearsAnothersLockout(t *testing.T) {
	t.Parallel()
	w := newTwoCompanies(t)
	w.setPasswordAt(t, w.mA, choicePassword, settled)
	w.setPassword(t, w.mB, "b-own-password")
	for range person.MaxFailedLogins - 1 {
		if _, err := w.login(t, "guess-for-b"); !errors.Is(err, command.ErrInvalidCredentials) {
			t.Fatalf("a wrong guess: %v", err)
		}
	}
	res, err := w.login(t, choicePassword)
	if err != nil || res.MembershipID != w.mA.ID() {
		t.Fatalf("the right password of A: %v in %s, want a session in A", err, res.MembershipID)
	}
	if l := loginOf(t, w.rig.logins, w.mA.ID()); l.FailedLoginCount() != 0 || l.IsLocked(testNow) {
		t.Fatalf("A's login after its own sign-in: count %d locked %v, want cleared", l.FailedLoginCount(), l.IsLocked(testNow))
	}
	if l := loginOf(t, w.rig.logins, w.mB.ID()); l.FailedLoginCount() != person.MaxFailedLogins-1 || l.IsLocked(testNow) {
		t.Fatalf("B's login after the sign-in at A: count %d locked %v, want %d and open (neither cleared nor counted)",
			l.FailedLoginCount(), l.IsLocked(testNow), person.MaxFailedLogins-1)
	}
	if _, err := w.login(t, "guess-for-b"); !errors.Is(err, command.ErrInvalidCredentials) && !errors.Is(err, command.ErrAccountLocked) {
		t.Fatalf("the tenth wrong guess: %v", err)
	}
	if !loginOf(t, w.rig.logins, w.mB.ID()).IsLocked(testNow) {
		t.Fatal("B's login is not locked after ten wrong guesses: the sign-in at A cleared B's count")
	}
	if res, err := w.login(t, "b-own-password"); err == nil || res.MembershipID == w.mB.ID() {
		t.Fatalf("B's own password while B is locked: %v in %s, want refused", err, res.MembershipID)
	}
}

// ADR 0079 amendment fix round 2: an attempt counts as a failure only when no current login
// accepts the password. A person whose companies hold different passwords signs in to A again and
// again with A's: B's login, which rejects it, is never counted against, never locked, and B's own
// password still signs in there.
func TestLogin_SignInsAtOneCompanyNeverCountAgainstAnother(t *testing.T) {
	t.Parallel()
	w := newTwoCompanies(t)
	w.setPasswordAt(t, w.mA, choicePassword, settled) // older than the window (fix round 3, test b)
	w.setPassword(t, w.mB, "b-own-password")
	for i := range person.MaxFailedLogins + 1 {
		if res, err := w.login(t, choicePassword); err != nil || res.MembershipID != w.mA.ID() {
			t.Fatalf("sign-in %d at A: %v in %s", i+1, err, res.MembershipID)
		}
	}
	if l := loginOf(t, w.rig.logins, w.mB.ID()); l.FailedLoginCount() != 0 || l.IsLocked(testNow) || !l.LastFailedLoginAt().IsZero() {
		t.Fatalf("B's login after sign-ins at A: count %d locked %v last failed %v, want untouched",
			l.FailedLoginCount(), l.IsLocked(testNow), l.LastFailedLoginAt())
	}
	if res, err := w.login(t, "b-own-password"); err != nil || res.MembershipID != w.mB.ID() {
		t.Fatalf("B's own password: %v in %s, want a session in B", err, res.MembershipID)
	}
}

// Fix round 3, N1: a password set inside the lockout window never undoes an attempt elsewhere.
// Whoever controls A's password (A's admin) cycles it through guesses and signs in with each: A
// accepts every one, yet each was really verified against B's hash, so each counts on B; the tenth
// locks B, and B's company gets the lock event.
func TestLogin_CyclingOneCompanysPasswordThroughGuessesLocksAnother(t *testing.T) {
	t.Parallel()
	w := newTwoCompanies(t)
	w.setPasswordAt(t, w.mB, "b-own-password", settled)
	for i := range person.MaxFailedLogins {
		guess := fmt.Sprintf("guess-for-b-%02d", i)
		w.setPassword(t, w.mA, guess)
		if res, err := w.login(t, guess); err != nil || res.MembershipID != w.mA.ID() {
			t.Fatalf("guess %d through A: %v in %s, want a session in A", i+1, err, res.MembershipID)
		}
	}
	b := loginOf(t, w.rig.logins, w.mB.ID())
	if b.FailedLoginCount() != person.MaxFailedLogins || !b.IsLocked(testNow) {
		t.Fatalf("B after %d guesses through A: count %d locked %v, want locked", person.MaxFailedLogins, b.FailedLoginCount(), b.IsLocked(testNow))
	}
	if n := lockEventsOf(w.rig.logins.Events, w.mB.ID()); n != 1 {
		t.Fatalf("%d lock events for B, want 1", n)
	}
}

// Fix round 3, N4: an attempt's events are its net effect. Nine wrong guesses leave B at nine; A's
// settled password then signs in: the attempt locked B on registration and undid it, so B's
// company gets no lock event and no unlock event from it.
func TestLogin_AnUndoneLockIsNeverAnnounced(t *testing.T) {
	t.Parallel()
	w := newTwoCompanies(t)
	w.setPasswordAt(t, w.mA, choicePassword, settled)
	w.setPassword(t, w.mB, "b-own-password")
	for range person.MaxFailedLogins - 1 {
		if _, err := w.login(t, "guess-for-b"); !errors.Is(err, command.ErrInvalidCredentials) {
			t.Fatalf("a wrong guess: %v", err)
		}
	}
	before := len(w.rig.logins.Events)
	if _, err := w.login(t, choicePassword); err != nil {
		t.Fatal(err)
	}
	for _, e := range w.rig.logins.Events[before:] {
		switch ev := e.(type) {
		case login.AccountLockedEvent:
			if ev.Owner.MembershipID == w.mB.ID() {
				t.Fatal("B's company was told of a lock the attempt undid")
			}
		case login.AccountUnlockedEvent:
			if ev.Owner.MembershipID == w.mB.ID() {
				t.Fatal("B's company was told of an unlock of a lock it was never told of")
			}
		}
	}
}

// One device per LOGIN (ADR 0079 amendment fix round 1, I1): a sign-in to company B ends only
// B's other sessions; the person's session in A stays current, and its family stays active.
func TestLogin_ASignInToOneCompanyLeavesTheOtherCompanysSession(t *testing.T) {
	t.Parallel()
	w := newTwoCompanies(t)
	w.setPassword(t, w.mB, "b-own-password")
	inA, err := w.login(t, choicePassword)
	if err != nil || inA.MembershipID != w.mA.ID() {
		t.Fatalf("sign in to A: %v", err)
	}
	inB, err := w.login(t, "b-own-password")
	if err != nil || inB.MembershipID != w.mB.ID() {
		t.Fatalf("sign in to B: %v", err)
	}
	claimsA, err := w.rig.issuer.Verify(inA.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	claimsB, err := w.rig.issuer.Verify(inB.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	stored := w.got(t)
	if stored.SessionIn(w.a.ID()) != person.SessionID(claimsA.FamilyID) || stored.SessionIn(w.b.ID()) != person.SessionID(claimsB.FamilyID) {
		t.Fatalf("sessions %v, want A's and B's both current", stored.Sessions())
	}
	if fams := w.activeFamilies(t); len(fams) != 2 {
		t.Fatalf("%d active sessions, want A's and B's", len(fams))
	}
	// A second sign-in to B (another device) replaces B's session only.
	again, err := w.login(t, "b-own-password")
	if err != nil {
		t.Fatal(err)
	}
	claimsB2, err := w.rig.issuer.Verify(again.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	ended, err := w.rig.families.GetByID(t.Context(), refreshtoken.FamilyID(claimsB.FamilyID))
	if err != nil || !ended.IsRevoked() || ended.RevokeReason() != refreshtoken.RevokeReasonSessionReplaced {
		t.Fatalf("B's first session: %v, want revoked as session_replaced", err)
	}
	stored = w.got(t)
	if stored.SessionIn(w.a.ID()) != person.SessionID(claimsA.FamilyID) || stored.SessionIn(w.b.ID()) != person.SessionID(claimsB2.FamilyID) {
		t.Fatalf("sessions %v, want A's untouched and B's the new one", stored.Sessions())
	}
}

func TestLogin_SuspendedSecondCompanyIsNotAChoice(t *testing.T) {
	t.Parallel()
	w := newTwoCompanies(t)
	w.rig.router.statuses = map[tenant.ID]tenant.Status{w.b.ID(): tenant.StatusSuspended}

	res, err := w.login(t, choicePassword)
	if err != nil {
		t.Fatalf("login with one usable company: %v", err)
	}
	if res.TenantID != w.a.ID() || res.MembershipID != w.mA.ID() {
		t.Fatalf("session in %s / %s, want the active company A", res.TenantID, res.MembershipID)
	}
	claims, err := w.rig.issuer.Verify(res.AccessToken)
	if err != nil || claims.TenantID != w.a.ID().String() {
		t.Fatalf("access token tenant %v (%v), want A", claims, err)
	}
}

func TestLogin_WrongPasswordNeverRevealsCompanies(t *testing.T) {
	t.Parallel()
	w := newTwoCompanies(t)
	_, err := w.login(t, "not-the-password")
	var required *command.CompanyChoiceRequiredError
	if errors.As(err, &required) || !errors.Is(err, command.ErrInvalidCredentials) {
		t.Fatalf("wrong password: %v, want invalid credentials and no choice", err)
	}
	if left, ok := command.AttemptsLeftFromError(err); !ok || left != person.MaxFailedLogins-1 {
		t.Fatalf("attempts left %d (%v), want the countdown of a first wrong password", left, ok)
	}
}

func TestChooseCompany_OpensTheSession(t *testing.T) {
	t.Parallel()
	w := newTwoCompanies(t)
	// An earlier session on another device, with B's login.
	pair, err := refreshmint.Mint()
	if err != nil {
		t.Fatal(err)
	}
	older, err := refreshtoken.NewFamily(refreshtoken.FamilyID(ids.NewV7().String()), w.person.ID(), w.b.ID(), "phone", pair.Hash, time.Hour, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.rig.families.Add(t.Context(), older); err != nil {
		t.Fatal(err)
	}
	choice := w.choice(t)

	res, err := w.chooser().Handle(t.Context(), command.ChooseCompanyCommand{Token: choice.Token, MembershipID: w.mB.ID(), DeviceLabel: "laptop"})
	if err != nil {
		t.Fatalf("choose B: %v", err)
	}
	if res.TenantID != w.b.ID() || res.MembershipID != w.mB.ID() || res.PersonID != w.person.ID() || res.RefreshTokenPlain == "" {
		t.Fatalf("session %+v, want company B", res)
	}
	claims, err := w.rig.issuer.Verify(res.AccessToken)
	if err != nil || claims.TenantID != w.b.ID().String() || claims.MembershipID != w.mB.ID().String() {
		t.Fatalf("access token %+v (%v), want B's membership", claims, err)
	}
	fams := w.activeFamilies(t)
	if len(fams) != 1 || fams[0].TenantID() != w.b.ID() || fams[0].ID().String() != claims.FamilyID {
		t.Fatalf("active sessions %d, want the one in B the token names", len(fams))
	}
	gone, err := w.rig.families.GetByID(t.Context(), older.ID())
	if err != nil || !gone.IsRevoked() || gone.RevokeReason() != refreshtoken.RevokeReasonSessionReplaced {
		t.Fatalf("the older session: revoked %v reason %q (%v), want session_replaced", gone.IsRevoked(), gone.RevokeReason(), err)
	}
}

func TestChooseCompany_NotOffered(t *testing.T) {
	t.Parallel()
	w := newTwoCompanies(t)
	choice := w.choice(t)
	for _, id := range []membership.ID{membership.ID(ids.NewV7().String()), ""} {
		_, err := w.chooser().Handle(t.Context(), command.ChooseCompanyCommand{Token: choice.Token, MembershipID: id, DeviceLabel: "laptop"})
		if !errors.Is(err, command.ErrCompanyNotOffered) {
			t.Fatalf("choose %q: %v, want ErrCompanyNotOffered", id, err)
		}
	}
	if _, err := w.chooser().Handle(t.Context(), command.ChooseCompanyCommand{Token: "not-a-token", MembershipID: w.mB.ID(), DeviceLabel: "laptop"}); !errors.Is(err, signin.ErrCompanyChoiceExpired) {
		t.Fatalf("a malformed token: %v, want signin.ErrCompanyChoiceExpired", err)
	}
	if fams := w.activeFamilies(t); len(fams) != 0 {
		t.Fatalf("%d sessions, want none", len(fams))
	}
}

func TestChooseCompany_PasswordChangedSince(t *testing.T) {
	t.Parallel()
	w := newTwoCompanies(t)
	choice := w.choice(t)
	w.setPassword(t, w.mA, choicePassword) // A's login changed since (its stamp rotated)

	// a change of any offered login ends the whole choice, the other company's included
	_, err := w.chooser().Handle(t.Context(), command.ChooseCompanyCommand{Token: choice.Token, MembershipID: w.mB.ID(), DeviceLabel: "laptop"})
	if !errors.Is(err, signin.ErrCompanyChoiceExpired) {
		t.Fatalf("choose after a password change: %v, want signin.ErrCompanyChoiceExpired", err)
	}
	if fams := w.activeFamilies(t); len(fams) != 0 {
		t.Fatalf("%d sessions, want none", len(fams))
	}
}

// Review T4-6 M1: a company choice is used once. The first choice opens a session, which moves the
// person's current session off the one the token was offered under, so the same token (or one
// offered before any later sign-in) is refused and no second session opens.
func TestChooseCompany_TheTokenIsUsedOnce(t *testing.T) {
	t.Parallel()
	w := newTwoCompanies(t)
	choice := w.choice(t)
	first, err := w.chooser().Handle(t.Context(), command.ChooseCompanyCommand{Token: choice.Token, MembershipID: w.mB.ID(), DeviceLabel: "laptop"})
	if err != nil {
		t.Fatalf("the first choice: %v", err)
	}

	for _, id := range []membership.ID{w.mB.ID(), w.mA.ID()} {
		_, err := w.chooser().Handle(t.Context(), command.ChooseCompanyCommand{Token: choice.Token, MembershipID: id, DeviceLabel: "laptop"})
		if !errors.Is(err, signin.ErrCompanyChoiceExpired) {
			t.Fatalf("the same token again for %s: %v, want signin.ErrCompanyChoiceExpired", id, err)
		}
	}
	fams := w.activeFamilies(t)
	if len(fams) != 1 || fams[0].TenantID() != first.TenantID {
		t.Fatalf("%d sessions after the replay, want the first choice's alone", len(fams))
	}
}

// Review T4-6 (carried to Task 7): a sign-out after the choice empties the person's current session
// again, back to what it was when the token was offered; the token stays used all the same (the
// count of sessions opened only grows).
func TestChooseCompany_SignOutDoesNotReviveTheToken(t *testing.T) {
	t.Parallel()
	w := newTwoCompanies(t)
	choice := w.choice(t)
	first, err := w.chooser().Handle(t.Context(), command.ChooseCompanyCommand{Token: choice.Token, MembershipID: w.mB.ID(), DeviceLabel: "laptop"})
	if err != nil {
		t.Fatalf("the first choice: %v", err)
	}
	logout := command.NewLogoutHandler(w.rig.families, w.rig.persons, fakeUoW{}, func() time.Time { return testNow })
	if err := logout.Handle(t.Context(), command.LogoutCommand{RefreshTokenPlain: first.RefreshTokenPlain, Reason: "user-logout"}); err != nil {
		t.Fatalf("sign out: %v", err)
	}
	if got := onlySession(t, w.got(t)); got != "" {
		t.Fatalf("current session after the sign-out %q, want none (as when the token was offered)", got)
	}

	_, err = w.chooser().Handle(t.Context(), command.ChooseCompanyCommand{Token: choice.Token, MembershipID: w.mA.ID(), DeviceLabel: "laptop"})
	if !errors.Is(err, signin.ErrCompanyChoiceExpired) {
		t.Fatalf("the same token after a sign-out: %v, want signin.ErrCompanyChoiceExpired", err)
	}
	if fams := w.activeFamilies(t); len(fams) != 0 {
		t.Fatalf("%d sessions after the replay, want none", len(fams))
	}
}

// got is the person as stored now.
func (w twoCompanies) got(t *testing.T) *person.Person {
	t.Helper()
	p, err := w.rig.persons.GetByID(t.Context(), w.person.ID())
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// A choice offered before the person signed in again (the stamp unchanged) is no longer current.
func TestChooseCompany_SignedInSince(t *testing.T) {
	t.Parallel()
	w := newTwoCompanies(t)
	stale := w.choice(t)
	if _, err := w.chooser().Handle(t.Context(), command.ChooseCompanyCommand{Token: w.choice(t).Token, MembershipID: w.mA.ID(), DeviceLabel: "phone"}); err != nil {
		t.Fatalf("a later choice: %v", err)
	}
	_, err := w.chooser().Handle(t.Context(), command.ChooseCompanyCommand{Token: stale.Token, MembershipID: w.mB.ID(), DeviceLabel: "laptop"})
	if !errors.Is(err, signin.ErrCompanyChoiceExpired) {
		t.Fatalf("a choice offered before the last sign-in: %v, want signin.ErrCompanyChoiceExpired", err)
	}
}

func TestChooseCompany_CompanySuspendedSince(t *testing.T) {
	t.Parallel()
	w := newTwoCompanies(t)
	choice := w.choice(t)
	w.rig.router.statuses = map[tenant.ID]tenant.Status{w.b.ID(): tenant.StatusSuspended}

	_, err := w.chooser().Handle(t.Context(), command.ChooseCompanyCommand{Token: choice.Token, MembershipID: w.mB.ID(), DeviceLabel: "laptop"})
	if !errors.Is(err, command.ErrTenantSuspended) {
		t.Fatalf("choose a company suspended since: %v, want ErrTenantSuspended", err)
	}
	if fams := w.activeFamilies(t); len(fams) != 0 {
		t.Fatalf("%d sessions, want none", len(fams))
	}

	// switched off there since: the choice is stale
	w.switchOff(t, w.a, w.mA)
	if _, err := w.chooser().Handle(t.Context(), command.ChooseCompanyCommand{Token: choice.Token, MembershipID: w.mA.ID(), DeviceLabel: "laptop"}); !errors.Is(err, signin.ErrCompanyChoiceExpired) {
		t.Fatalf("choose a company switched off since: %v, want signin.ErrCompanyChoiceExpired", err)
	}
}

// The company-choice budget is spent per person once the token verifies; a spent budget refuses
// before any session work.
func TestChooseCompany_SpendsThePersonsBudget(t *testing.T) {
	t.Parallel()
	w := newTwoCompanies(t)
	choice := w.choice(t)
	spent := &recordingAttempts{refuse: true}
	_, err := w.rig.handler.NewChooseCompany(spent).Handle(t.Context(), command.ChooseCompanyCommand{Token: choice.Token, MembershipID: w.mB.ID(), DeviceLabel: "laptop"})
	var tooMany *signin.TooManyAttemptsError
	if !errors.As(err, &tooMany) || len(spent.keys) != 1 || spent.keys[0] != w.person.ID().String() {
		t.Fatalf("spent budget: %v keys %v, want 429 keyed by the person", err, spent.keys)
	}
	unverified := &recordingAttempts{}
	if _, err := w.rig.handler.NewChooseCompany(unverified).Handle(t.Context(), command.ChooseCompanyCommand{Token: "forged", MembershipID: w.mB.ID()}); !errors.Is(err, signin.ErrCompanyChoiceExpired) || len(unverified.keys) != 0 {
		t.Fatalf("an unverifiable token: %v keys %v, want expired and no budget spent", err, unverified.keys)
	}
}

// recordingAttempts records each key spent; refuse spends nothing and refuses.
type recordingAttempts struct {
	refuse bool
	keys   []string
}

func (r *recordingAttempts) Allow(key string) (bool, time.Duration) {
	r.keys = append(r.keys, key)
	return !r.refuse, time.Minute
}

// ----- refresh -----------------------------------------------------------------

// refreshInTwo seeds a person Active in companies A and B with a session (family) in B.
func refreshInTwo(t *testing.T) (*refreshRig, refreshFixture, *membership.Membership) {
	t.Helper()
	rig := newRefreshRig(t)
	fx := seedFullRefreshFixture(t, rig) // A
	b := newTenantWithSlug(t, "refresh-beta")
	if err := rig.tenants.Add(t.Context(), b); err != nil {
		t.Fatal(err)
	}
	mB := activeMembership(t, fx.person, b)
	if err := rig.memberships.Add(t.Context(), mB); err != nil {
		t.Fatalf("Active in B too: %v", err)
	}
	seedPassword(t, rig.logins, mB, "b-own-password")
	fx.plaintext = seedFamilyForPerson(t, rig, fx.person, b)
	fx.tenant = b
	return rig, fx, mB
}

func TestRefresh_StaysInTheFamilysCompany(t *testing.T) {
	t.Parallel()
	rig, fx, mB := refreshInTwo(t)
	res, err := rig.handler.Handle(t.Context(), command.RefreshCommand{RefreshTokenPlain: fx.plaintext})
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if res.TenantID != fx.tenant.ID() || res.MembershipID != mB.ID() {
		t.Fatalf("refreshed into %s / %s, want B's %s", res.TenantID, res.MembershipID, mB.ID())
	}
	claims, err := rig.issuer.Verify(res.AccessToken)
	if err != nil || claims.MembershipID != mB.ID().String() {
		t.Fatalf("token membership %v (%v), want B's", claims, err)
	}
}

func TestRefresh_SwitchedOffInThatCompany(t *testing.T) {
	t.Parallel()
	rig, fx, mB := refreshInTwo(t)
	if err := rig.memberships.UpdateByID(t.Context(), fx.tenant.ID(), mB.ID(), func(m *membership.Membership) (bool, error) {
		return true, m.SwitchOff("on leave", testNow)
	}); err != nil {
		t.Fatal(err)
	}
	_, err := rig.handler.Handle(t.Context(), command.RefreshCommand{RefreshTokenPlain: fx.plaintext})
	if !errors.Is(err, command.ErrRefreshRejected) {
		t.Fatalf("refresh after the switch-off in B: %v, want ErrRefreshRejected", err)
	}
	fams, err := rig.families.ListActiveForPerson(t.Context(), fx.person.ID())
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range fams {
		if f.TenantID() == fx.tenant.ID() {
			t.Fatalf("B's family %s is still active, want it revoked", f.ID())
		}
	}
}

// Owner decision 4 (2026-12-08), unchanged by the ADR 0079 amendment: every sign-in names the
// company it opens in on the person's SessionStartedEvent, which tells each other company where
// the person is current that they signed in elsewhere (the notifications subscriber), never which.
func TestLogin_TheSessionNamesItsCompanyForTheOtherCompanies(t *testing.T) {
	t.Parallel()
	w := newTwoCompanies(t)
	w.person.PullEvents()
	w.signedInTo(t, w.mA)
	var started []person.SessionCompany
	for _, e := range w.person.PullEvents() {
		if ev, ok := e.(person.SessionStartedEvent); ok {
			started = append(started, ev.Company)
		}
	}
	want := person.SessionCompany{TenantID: w.a.ID().String(), MembershipID: w.mA.ID().String()}
	if len(started) != 1 || started[0] != want {
		t.Fatalf("sessions started %+v, want one in A %+v", started, want)
	}
}
