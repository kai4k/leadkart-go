package command_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/leadkart/leadkart-go/internal/common/config"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/faketest"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/argon2"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/app/permissions"
	"github.com/leadkart/leadkart-go/internal/identity/app/refreshmint"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership/membershiptest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/passwordpolicy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken/refreshtokentest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/role"
	"github.com/leadkart/leadkart-go/internal/identity/domain/signin"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant/tenanttest"
)

// company_session_test.go — ADR 0079 and its amendment: a person Active in several companies
// switches company while signed in. The switch opens a session in the other company and ends every
// other one (one device per login); only an Active membership of the caller whose login the
// session's sign-in proved, its stamp unchanged since, is a target.

// signedInTo is the person of w signed in to m's company through a company choice: the session the
// switch starts from.
func (w twoCompanies) signedInTo(t *testing.T, m *membership.Membership) command.LoginResult {
	t.Helper()
	res, err := w.chooser().Handle(t.Context(), command.ChooseCompanyCommand{Token: w.choice(t).Token, MembershipID: m.ID(), DeviceLabel: switchDevice})
	if err != nil {
		t.Fatalf("sign in to %s: %v", m.TenantID(), err)
	}
	return res
}

// switchDevice is the device label of the session a switch starts from.
const switchDevice = "Chrome on the office laptop"

// switchCmd is the switch of the session from to membership to, as the port builds it from the
// access token of from.
func (w twoCompanies) switchCmd(t *testing.T, from command.LoginResult, to memberid.ID) command.SwitchCompanyCommand {
	t.Helper()
	claims, err := w.rig.issuer.Verify(from.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	return command.SwitchCompanyCommand{PersonID: w.person.ID(), Stamp: claims.SecurityStamp,
		CurrentFamily: refreshtoken.FamilyID(claims.FamilyID), CurrentMembership: memberid.ID(claims.MembershipID), MembershipID: to}
}

func (w twoCompanies) switcher() command.SwitchCompanyHandler {
	return w.rig.handler.NewSwitchCompany(unlimitedAttempts{})
}

func TestSwitchCompany_OpensTheOtherCompany(t *testing.T) {
	t.Parallel()
	w := newTwoCompanies(t)
	inA := w.signedInTo(t, w.mA)
	before := w.activeFamilies(t)

	res, err := w.switcher().Handle(t.Context(), w.switchCmd(t, inA, w.mB.ID()))
	if err != nil {
		t.Fatalf("switch to B: %v", err)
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
		t.Fatalf("%d active sessions, want the one in B the token names", len(fams))
	}
	// review T7 M6: a switch is the same device, so the new session keeps its label (behind the
	// BFF the request's User-Agent is the server's)
	if got := fams[0].DeviceLabel(); got != switchDevice {
		t.Fatalf("the switched session's device %q, want the one switched from %q", got, switchDevice)
	}
	if got := onlySession(t, w.got(t)); got.String() != claims.FamilyID {
		t.Fatalf("current session %q, want the new one %q", got, claims.FamilyID)
	}
	if len(before) != 1 {
		t.Fatalf("%d sessions before the switch, want the one in A", len(before))
	}
	old, err := w.rig.families.GetByID(t.Context(), before[0].ID())
	if err != nil || !old.IsRevoked() || old.RevokeReason() != refreshtoken.RevokeReasonCompanySwitched {
		t.Fatalf("A's session: revoked %v reason %q (%v), want company_switched", old.IsRevoked(), old.RevokeReason(), err)
	}
}

// A switch continues the sign-in: it does not restart the absolute session lifetime.
func TestSwitchCompany_DoesNotExtendTheSignInPastItsAbsoluteLifetime(t *testing.T) {
	t.Parallel()
	w := newTwoCompanies(t)
	deadline := w.rig.clock.Add(config.MaxRefreshAbsoluteTTL)
	inA := w.signedInTo(t, w.mA)

	cmd := w.switchCmd(t, inA, w.mB.ID())
	*w.rig.clock = deadline.Add(-time.Hour)
	inB, err := w.switcher().Handle(t.Context(), cmd)
	if err != nil {
		t.Fatalf("switch inside the lifetime: %v", err)
	}
	// Loaded before the second switch, refreshed after it: the refresh spends the session.
	switched := w.activeFamilies(t)

	cmd = w.switchCmd(t, inB, w.mA.ID())
	*w.rig.clock = deadline.Add(time.Second)
	if _, err := w.switcher().Handle(t.Context(), cmd); !errors.Is(err, command.ErrSessionNotCurrent) {
		t.Fatalf("switch after the deadline: %v, want ErrSessionNotCurrent", err)
	}

	for _, f := range switched {

		if got := f.CurrentToken().ExpiresAt(); got.After(deadline) {
			t.Fatalf("the switched session's token expires %v, past the sign-in's deadline %v", got, deadline)
		}
		// A refresh of the switched session counts from the sign-in too.
		refresh := func(next string, at time.Time) error {
			candidate, err := refreshtoken.NewTokenHash(strings.Repeat(next, 64))
			if err != nil {
				t.Fatal(err)
			}
			_, err = f.RotateWithGrace(refreshtoken.RotationParams{
				NextTokenID: refreshtoken.TokenID(ids.NewV7().String()), Presented: f.CurrentToken().Hash(), Candidate: candidate,
				TTL: config.MaxRefreshAbsoluteTTL, AbsoluteTTL: config.MaxRefreshAbsoluteTTL, Now: at,
			})
			return err
		}
		if err := refresh("a", deadline.Add(-time.Minute)); err != nil {
			t.Fatalf("refresh inside the lifetime: %v", err)
		}
		if got := f.CurrentToken().ExpiresAt(); !got.Equal(deadline) {
			t.Fatalf("the refreshed token expires %v, want the sign-in's deadline %v", got, deadline)
		}
		if err := refresh("b", deadline.Add(time.Second)); !errors.Is(err, refreshtoken.ErrSessionExpired) {
			t.Fatalf("refresh after the deadline: %v, want ErrSessionExpired", err)
		}
	}
}

// Review Focus 4: a switch to a membership of another person, to one the caller left or was
// switched off from, or to one that does not exist is refused, and no session opens.
func TestSwitchCompany_RefusesAMembershipThatIsNotYours(t *testing.T) {
	t.Parallel()
	w := newTwoCompanies(t)
	inA := w.signedInTo(t, w.mA)

	someoneElse := newPersonWithEmail(t, faketest.New(t).Email("someone.else"), "Someone", "Else")
	theirs := activeMembership(t, someoneElse, w.b)
	seedLoginCandidate(t, w.rig, someoneElse, theirs, choicePassword)

	left := w.mB
	if err := w.rig.memberships.UpdateByID(t.Context(), w.b.ID(), left.ID(), func(m *membership.Membership) (bool, error) {
		return true, m.MarkLeft("moved on", membership.HandoverPlan{}, testNow)
	}); err != nil {
		t.Fatal(err)
	}

	for name, id := range map[string]memberid.ID{
		"another person's":      theirs.ID(),
		"one the caller left":   left.ID(),
		"one that is not there": memberid.ID(ids.NewV7().String()),
		"not an id":             "not-an-id",
		"none":                  "",
	} {
		_, err := w.switcher().Handle(t.Context(), w.switchCmd(t, inA, id))
		if !errors.Is(err, command.ErrCompanyNotYours) {
			t.Errorf("switch to %s membership: %v, want ErrCompanyNotYours", name, err)
		}
	}
	fams := w.activeFamilies(t)
	if len(fams) != 1 || fams[0].TenantID() != w.a.ID() {
		t.Fatalf("%d active sessions after the refusals, want A's alone", len(fams))
	}
}

// The switch is decided on the session it is asked from as it is NOW, in the session transaction:
// a session ended since (a sign-in elsewhere) or a credential changed since opens nothing.
func TestSwitchCompany_RefusesASessionThatIsNoLongerCurrent(t *testing.T) {
	t.Parallel()
	w := newTwoCompanies(t)
	inA := w.signedInTo(t, w.mA)
	replaced := w.switchCmd(t, inA, w.mB.ID())
	w.signedInTo(t, w.mA) // signed in again on another device: inA is over

	if _, err := w.switcher().Handle(t.Context(), replaced); !errors.Is(err, command.ErrSessionNotCurrent) {
		t.Fatalf("switch from a replaced session: %v, want ErrSessionNotCurrent", err)
	}

	stale := w.switchCmd(t, w.signedInTo(t, w.mA), w.mB.ID())
	w.setPassword(t, w.mA, choicePassword) // the current company's login changed since
	if _, err := w.switcher().Handle(t.Context(), stale); !errors.Is(err, command.ErrSessionNotCurrent) {
		t.Fatalf("switch after a password change: %v, want ErrSessionNotCurrent", err)
	}
	for _, f := range w.activeFamilies(t) {
		if f.TenantID() == w.b.ID() {
			t.Fatal("a refused switch opened a session in B")
		}
	}
}

// The target company's members may not sign in now: its status, by name, and no session.
func TestSwitchCompany_SuspendedCompany(t *testing.T) {
	t.Parallel()
	w := newTwoCompanies(t)
	inA := w.signedInTo(t, w.mA)
	w.rig.router.statuses = map[tenancy.ID]tenant.Status{w.b.ID(): tenant.StatusSuspended}

	if _, err := w.switcher().Handle(t.Context(), w.switchCmd(t, inA, w.mB.ID())); !errors.Is(err, command.ErrTenantSuspended) {
		t.Fatalf("switch to a suspended company: %v, want ErrTenantSuspended", err)
	}
	fams := w.activeFamilies(t)
	if len(fams) != 1 || fams[0].TenantID() != w.a.ID() {
		t.Fatalf("%d active sessions, want A's alone", len(fams))
	}
}

// A switch spends the person's company_choice budget before anything is read; a spent budget
// switches nothing.
func TestSwitchCompany_SpendsThePersonsBudget(t *testing.T) {
	t.Parallel()
	w := newTwoCompanies(t)
	inA := w.signedInTo(t, w.mA)
	spent := &recordingAttempts{refuse: true}
	_, err := w.rig.handler.NewSwitchCompany(spent).Handle(t.Context(), w.switchCmd(t, inA, w.mB.ID()))
	var tooMany *signin.TooManyAttemptsError
	if !errors.As(err, &tooMany) || tooMany.RetryAfter != time.Minute || len(spent.keys) != 1 || spent.keys[0] != w.person.ID().String() {
		t.Fatalf("spent budget: %v keys %v, want 429 keyed by the person", err, spent.keys)
	}
	fams := w.activeFamilies(t)
	if len(fams) != 1 || fams[0].TenantID() != w.a.ID() {
		t.Fatalf("%d active sessions, want A's alone", len(fams))
	}
}

// A switch opens a session, so a company-choice token offered before it is used up too.
func TestSwitchCompany_UsesUpAnEarlierChoice(t *testing.T) {
	t.Parallel()
	w := newTwoCompanies(t)
	inA := w.signedInTo(t, w.mA)
	pending := w.choice(t) // offered on another device after that sign-in, not yet chosen
	if _, err := w.switcher().Handle(t.Context(), w.switchCmd(t, inA, w.mB.ID())); err != nil {
		t.Fatalf("switch: %v", err)
	}
	if _, err := w.chooser().Handle(t.Context(), command.ChooseCompanyCommand{Token: pending.Token, MembershipID: w.mA.ID(), DeviceLabel: "phone"}); !errors.Is(err, signin.ErrCompanyChoiceExpired) {
		t.Fatalf("a choice offered before the switch: %v, want signin.ErrCompanyChoiceExpired", err)
	}
}

// Review T7 M7: the caller's own membership that is switched off (Inactive) is no switch target:
// its members may not sign in.
func TestSwitchCompany_RefusesYourSwitchedOffMembership(t *testing.T) {
	t.Parallel()
	w := newTwoCompanies(t)
	inA := w.signedInTo(t, w.mA)
	if err := w.rig.memberships.UpdateByID(t.Context(), w.b.ID(), w.mB.ID(), func(m *membership.Membership) (bool, error) {
		return true, m.SwitchOff("on long leave", testNow)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.switcher().Handle(t.Context(), w.switchCmd(t, inA, w.mB.ID())); !errors.Is(err, command.ErrCompanyNotYours) {
		t.Fatalf("switch to your switched-off membership: %v, want ErrCompanyNotYours", err)
	}
	fams := w.activeFamilies(t)
	if len(fams) != 1 || fams[0].TenantID() != w.a.ID() {
		t.Fatalf("%d active sessions, want A's alone", len(fams))
	}
}

// Review T7 M5: a switch to the company the session is already in is refused before anything is
// spent or opened (any spelling of the id): the session goes on as it was.
func TestSwitchCompany_RefusesTheCurrentCompany(t *testing.T) {
	t.Parallel()
	w := newTwoCompanies(t)
	inA := w.signedInTo(t, w.mA)
	before := w.activeFamilies(t)
	spent := &recordingAttempts{}
	for _, id := range []memberid.ID{w.mA.ID(), memberid.ID(strings.ToUpper(w.mA.ID().String()))} {
		if _, err := w.rig.handler.NewSwitchCompany(spent).Handle(t.Context(), w.switchCmd(t, inA, id)); !errors.Is(err, command.ErrAlreadyCurrent) {
			t.Fatalf("switch to the current company as %q: %v, want ErrAlreadyCurrent", id, err)
		}
	}
	if len(spent.keys) != 0 {
		t.Fatalf("budget spent %v, want none", spent.keys)
	}
	fams := w.activeFamilies(t)
	if len(fams) != 1 || len(before) != 1 || fams[0].ID() != before[0].ID() {
		t.Fatalf("%d active sessions after the refusal, want the one it started from", len(fams))
	}
}

// ADR 0079 amendment, goal 1: the switch lists and opens only what the sign-in proved. A target
// whose login changed since the sign-in (an admin reset it, a new temporary password) is refused:
// the person signs in again with that company's password.
func TestSwitchCompany_RefusesATargetWhoseLoginChangedSinceTheSignIn(t *testing.T) {
	t.Parallel()
	w := newTwoCompanies(t)
	inA := w.signedInTo(t, w.mA)
	w.setPassword(t, w.mB, "b-reset-since")

	if _, err := w.switcher().Handle(t.Context(), w.switchCmd(t, inA, w.mB.ID())); !errors.Is(err, command.ErrCompanyNotYours) {
		t.Fatalf("switch to a login changed since the sign-in: %v, want ErrCompanyNotYours", err)
	}
	fams := w.activeFamilies(t)
	if len(fams) != 1 || fams[0].TenantID() != w.a.ID() {
		t.Fatalf("%d active sessions, want A's alone", len(fams))
	}
}

// The new session of a switch proves what the old one did: a switch back is allowed.
func TestSwitchCompany_CarriesTheProvenSet(t *testing.T) {
	t.Parallel()
	w := newTwoCompanies(t)
	inA := w.signedInTo(t, w.mA)
	inB, err := w.switcher().Handle(t.Context(), w.switchCmd(t, inA, w.mB.ID()))
	if err != nil {
		t.Fatalf("switch to B: %v", err)
	}
	back, err := w.switcher().Handle(t.Context(), w.switchCmd(t, inB, w.mA.ID()))
	if err != nil || back.TenantID != w.a.ID() {
		t.Fatalf("switch back to A: %v in %s, want A", err, back.TenantID)
	}
}

// Review T15 M3: a role change in the company the session is in rotates that login's stamp after
// the sign-in; the refreshed session proves it again, so a switch away and back still opens.
func TestSwitchCompany_ARotatedStampOfTheCurrentCompanyStillSwitchesBack(t *testing.T) {
	t.Parallel()
	w := newTwoCompanies(t)
	inA := w.signedInTo(t, w.mA)
	if err := w.rig.logins.UpdateByID(t.Context(), login.OwnerOf(w.mA), func(l *login.Login) (bool, error) {
		return true, l.RotateSecurityStamp("role_changed", person.NewSecurityStamp(ids.NewV7()), testNow)
	}); err != nil {
		t.Fatal(err)
	}
	away := w.switchCmd(t, inA, w.mB.ID())
	away.Stamp = loginOf(t, w.rig.logins, w.mA.ID()).SecurityStamp().String() // the refreshed token's
	inB, err := w.switcher().Handle(t.Context(), away)
	if err != nil {
		t.Fatalf("switch to B: %v", err)
	}
	if back, err := w.switcher().Handle(t.Context(), w.switchCmd(t, inB, w.mA.ID())); err != nil || back.TenantID != w.a.ID() {
		t.Fatalf("switch back to A after its stamp rotated: %v, want A", err)
	}
}

// ADR 0079 amendment, goal 1: the switch opens only the companies the sign-in proved. The person
// is Active in a third company whose login has another password: the sign-in that proved A and B
// never offers it, and a switch to it is refused; B, proved, opens.
func TestSwitchCompany_RefusesACompanyTheSignInDidNotProve(t *testing.T) {
	t.Parallel()
	w := newTwoCompanies(t)
	_, inC := w.join(t, "gamma", "Gamma", "gamma-own-passw0rd")
	choice := w.choice(t)
	for _, c := range choice.Companies {
		if c.MembershipID == inC.ID() {
			t.Fatal("the choice offered a company whose password the sign-in did not prove")
		}
	}
	inA := w.signedInTo(t, w.mA)

	if _, err := w.switcher().Handle(t.Context(), w.switchCmd(t, inA, inC.ID())); !errors.Is(err, command.ErrCompanyNotYours) {
		t.Fatalf("switch to a company not proved: %v, want ErrCompanyNotYours", err)
	}
	if res, err := w.switcher().Handle(t.Context(), w.switchCmd(t, inA, w.mB.ID())); err != nil || res.TenantID != w.b.ID() {
		t.Fatalf("switch to B, proved: %v", err)
	}
}

// A change-password that verified the OLD password must not overwrite a
// password set in the gap between its verify and its write (fix round 12,
// item 5): otherwise an attacker's in-flight change, started with the stolen
// password, commits after the victim's reset and takes the account back.
func TestChangePassword_PasswordReplacedBetweenVerifyAndWrite_IsRefused(t *testing.T) {
	t.Parallel()
	const current = "correct horse battery staple"
	w := newPasswordMember(t, current)
	oldHash := w.hash(t).String()

	victimHashStr, err := argon2.Hash("the-victims-fresh-password-1")
	if err != nil {
		t.Fatal(err)
	}
	victimHash, err := person.NewPasswordHash(victimHashStr)
	if err != nil {
		t.Fatal(err)
	}

	var raced atomic.Bool
	h := w.plainHandler().
		WithPasswordVerifier(func(password, encoded string) error {
			verr := argon2.Verify(password, encoded)
			if verr == nil && encoded == oldHash && raced.CompareAndSwap(false, true) {
				// The victim resets the password now: after the attacker's
				// verify passed, before the attacker's write.
				if err := w.logins.UpdateByID(t.Context(), login.OwnerOf(w.m), func(loaded *login.Login) (bool, error) {
					return true, loaded.ChangePassword(victimHash, person.NewSecurityStamp(ids.NewV7()), testNow)
				}); err != nil {
					t.Errorf("victim's change in the gap: %v", err)
				}
			}
			return verr
		})

	err = h.Handle(t.Context(), w.change(current, "Attackers-Own-Password-Chosen-77!"))
	if !errors.Is(err, command.ErrIncorrectCurrentPassword) {
		t.Fatalf("change that verified a replaced password = %v, want ErrIncorrectCurrentPassword", err)
	}
	if w.hash(t) != victimHash {
		t.Fatal("the stored password is not the victim's: the stale change overwrote it")
	}
}

// login_company_choice_test.go — ADR 0079 and its amendment (2026-12-09): a login is (company,
// email). A password that matches the login of more than one company the person may sign in to
// answers a company choice listing only those (no session); the choice opens the session in the
// company chosen; a refresh stays in its family's company.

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
	rig.router.names = map[tenancy.ID]string{a.ID(): "Zeta Pharma", b.ID(): "alpha labs"}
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

// One company's corrupted hash stops that company only: the password still signs the person in
// to the other one.
func TestLogin_AnUnreadableHashInOneCompanyLeavesTheOtherSigningIn(t *testing.T) {
	t.Parallel()
	w := newTwoCompanies(t)
	broken, err := person.NewPasswordHash("$argon2id$broken$$$but-long-enough-to-pass-length-floor-checks")
	if err != nil {
		t.Fatal(err)
	}
	w.rig.logins.Seed(login.UnmarshalFromDB(login.Snapshot{Owner: login.OwnerOf(w.mB), PasswordHash: broken, SecurityStamp: person.NewSecurityStamp(ids.NewV7())}))

	res, err := w.rig.handler.Handle(t.Context(), command.LoginCommand{Email: w.person.Email(), Password: choicePassword, DeviceLabel: "t"})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if res.MembershipID != w.mA.ID() {
		t.Fatalf("signed in to %q, want the readable company %q", res.MembershipID, w.mA.ID())
	}
	// It counts as a wrong password does: the accepting password here is not settled, so nothing is undone.
	if got := loginOf(t, w.rig.logins, w.mB.ID()).FailedLoginCount(); got != 1 {
		t.Fatalf("the unreadable login counts %d failures, want 1", got)
	}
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
		return true, l.ChangePassword(hashOf(t, password), person.NewSecurityStamp(ids.NewV7()), at)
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

// The registration that locks records the lock with it, so an attempt that locks B and then undoes
// that lock (nine wrong guesses, then A's settled password) tells B's company of both, in order.
func TestLogin_AnUndoneLockIsAnnouncedThenUnlocked(t *testing.T) {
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
	var got []string
	for _, e := range w.rig.logins.Events[before:] {
		switch ev := e.(type) {
		case login.AccountLockedEvent:
			if ev.Owner.MembershipID == w.mB.ID() {
				got = append(got, "locked")
			}
		case login.AccountUnlockedEvent:
			if ev.Owner.MembershipID == w.mB.ID() {
				got = append(got, "unlocked")
			}
		}
	}
	if !slices.Equal(got, []string{"locked", "unlocked"}) {
		t.Fatalf("B's events %v, want locked then unlocked", got)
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
	w.rig.router.statuses = map[tenancy.ID]tenant.Status{w.b.ID(): tenant.StatusSuspended}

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
	older, err := refreshtoken.NewFamily(refreshtoken.FamilyID(ids.NewV7().String()), refreshtoken.TokenID(ids.NewV7().String()), w.person.ID(), w.b.ID(), "phone", pair.Hash, time.Hour, testNow)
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
	for _, id := range []memberid.ID{memberid.ID(ids.NewV7().String()), ""} {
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

	for _, id := range []memberid.ID{w.mB.ID(), w.mA.ID()} {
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
	w.rig.router.statuses = map[tenancy.ID]tenant.Status{w.b.ID(): tenant.StatusSuspended}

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

// Task 12 (ADR 0068 D13): the tenant password policy is enforced by every
// command that sets a password, BEFORE anything is hashed.

var policyNow = func() time.Time { return testNow }

func requireViolation(t *testing.T, err error, rules ...string) {
	t.Helper()
	var v *tenant.PasswordPolicyViolation
	if !errors.As(err, &v) || !errors.Is(err, tenant.ErrPasswordPolicy) {
		t.Fatalf("err = %v, want a password policy violation", err)
	}
	if strings.Join(v.Rules, ",") != strings.Join(rules, ",") {
		t.Fatalf("rules = %v, want %v", v.Rules, rules)
	}
}

func TestRegisterTenant_RefusesAPasswordThatFailsTheDefaultPolicy(t *testing.T) {
	t.Parallel()
	deps := b2NewRegisterDeps()
	h := b2NewRegisterHandler(deps).WithArgonGate(saturatedGate(t))
	cmd := b2RegisterCmd(t)
	cmd.AdminPassword = "weak"

	_, err := h.Handle(t.Context(), cmd)
	// The saturated gate proves the policy is checked before any hashing: the
	// answer is the violation, not ErrBusy.
	requireViolation(t, err, tenant.PasswordRuleMinLength, tenant.PasswordRuleUppercase, tenant.PasswordRuleDigit, tenant.PasswordRuleSymbol)
	if all := deps.tenants.(*tenanttest.FakeRepository).All(); len(all) != 0 {
		t.Fatalf("a refused registration adds no tenant: %d", len(all))
	}
}

func TestCreateUser_EnforcesTheTargetTenantsPolicy(t *testing.T) {
	t.Parallel()
	addr, _ := email.New("recruit@example.test")
	lenient, lenientID := lenientTenantRepo(t)
	strictID := tenancy.ID("22222222-2222-2222-2222-222222222222") // default policy
	for _, tn := range []tenancy.ID{lenientID, strictID} {
		if _, err := lenient.GetByID(t.Context(), tn); err != nil {
			t.Fatalf("seed %s: %v", tn, err)
		}
	}
	persons := seedPersonRepo(t, nil)
	h := newCreateUserHandlerT(fakeUoW{}, persons, newFakeMembershipRepo(), lenient, policyNow, testNewPersonID, testNewMembershipID)

	// Length-only tenant: "short" (5) fails, "longenough" (10) passes.
	_, err := h.Handle(t.Context(), command.CreateUserCommand{Actor: superActor(t), TenantID: lenientID, Email: addr, Password: "short", FirstName: "R", LastName: "T"})
	requireViolation(t, err, tenant.PasswordRuleMinLength)
	if _, err := persons.GetByEmail(t.Context(), addr); !errors.Is(err, person.ErrNotFound) {
		t.Fatalf("a refused create must not add the person: %v", err)
	}
	if _, err := h.Handle(t.Context(), command.CreateUserCommand{Actor: superActor(t), TenantID: lenientID, Email: addr, Password: "longenough", FirstName: "R", LastName: "T"}); err != nil {
		t.Fatalf("lenient tenant, compliant password: %v", err)
	}

	// The default-policy tenant refuses the same password (owner ruling 2026-11-21: the
	// default length is now 8, so the ten characters of "longenough" no longer fail
	// min_length; the missing classes still refuse it).
	other, _ := email.New("other@example.test")
	_, err = h.Handle(t.Context(), command.CreateUserCommand{Actor: superActor(t), TenantID: strictID, Email: other, Password: "longenough", FirstName: "O", LastName: "T"})
	requireViolation(t, err, tenant.PasswordRuleUppercase, tenant.PasswordRuleDigit, tenant.PasswordRuleSymbol)
}

func TestCreateUser_PolicyIsCheckedBeforeHashing(t *testing.T) {
	t.Parallel()
	addr, _ := email.New("recruit@example.test")
	h := newCreateUserHandlerT(fakeUoW{}, seedPersonRepo(t, nil), newFakeMembershipRepo(), defaultTenantRepo(t), policyNow, testNewPersonID, testNewMembershipID).
		WithArgonGate(saturatedGate(t))
	_, err := h.Handle(t.Context(), command.CreateUserCommand{Actor: superActor(t),
		TenantID: tenancy.ID("11111111-1111-1111-1111-111111111111"), Email: addr,
		Password: strings.Repeat("Ab1!", 600), FirstName: "R", LastName: "T",
	})
	requireViolation(t, err, tenant.PasswordRuleMaxLength)
}

func TestCreateUser_UnknownTenantIsAnErrorNotASilentDefault(t *testing.T) {
	t.Parallel()
	addr, _ := email.New("recruit@example.test")
	h := newCreateUserHandlerT(fakeUoW{}, seedPersonRepo(t, nil), newFakeMembershipRepo(), tenanttest.NewFakeRepository(), policyNow, testNewPersonID, testNewMembershipID)
	_, err := h.Handle(t.Context(), command.CreateUserCommand{Actor: superActor(t),
		TenantID: tenancy.ID("33333333-3333-3333-3333-333333333333"), Email: addr, Password: "Tr0ub4dor&3-fresh-passphrase",
	})
	if !errors.Is(err, tenant.ErrNotFound) {
		t.Fatalf("err = %v, want tenant.ErrNotFound", err)
	}
}

func TestChangePassword_EnforcesTheCallersTenantPolicy(t *testing.T) {
	t.Parallel()
	const current = "Real-Current-Pw-9!"
	lenient, lenientID := lenientTenantRepo(t)
	strictID := tenancy.ID("22222222-2222-2222-2222-222222222222")

	cases := []struct {
		name     string
		tenantID tenancy.ID
		newPw    string
		rules    []string // nil = accepted
	}{
		{"strict tenant refuses a password without the classes (10 characters meet the 8-character default)", strictID, "abcdefgh12", []string{tenant.PasswordRuleUppercase, tenant.PasswordRuleSymbol}},
		{"lenient tenant accepts it", lenientID, "abcdefgh12", nil},
		{"no tenant context applies the default", "", "abcdefgh12", []string{tenant.PasswordRuleUppercase, tenant.PasswordRuleSymbol}},
		{"a tenant that is gone applies the default", tenancy.ID("33333333-3333-3333-3333-333333333333"), "abcdefgh12", []string{tenant.PasswordRuleUppercase, tenant.PasswordRuleSymbol}},
		{"a compliant password passes the default", strictID, "Brand-New-Passphrase-9!", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newPasswordMember(t, current)
			stamp := loginOf(t, w.logins, w.m.ID()).SecurityStamp()
			h := w.handler(lenient, passwordpolicy.Noop{}, unlimitedAttempts{}, policyNow())
			cmd := w.change(current, tc.newPw)
			cmd.TenantID = tc.tenantID
			err := h.Handle(t.Context(), cmd)
			if tc.rules == nil {
				if err != nil {
					t.Fatalf("unexpected %v", err)
				}
				return
			}
			requireViolation(t, err, tc.rules...)
			if loginOf(t, w.logins, w.m.ID()).SecurityStamp() != stamp {
				t.Fatal("a refused password must not rotate the stamp")
			}
		})
	}
}

// The policy is checked before the current password is verified and before any
// hashing: with every Argon2 slot taken, a violating new password and an oversize
// current password are answered without waiting for one.
func TestChangePassword_PolicyAndSizeBoundComeBeforeAnyHashing(t *testing.T) {
	t.Parallel()
	const current = "Real-Current-Pw-9!"
	w := newPasswordMember(t, current)
	h := w.handler(tenanttest.NewFakeRepository(), passwordpolicy.Noop{}, unlimitedAttempts{}, policyNow()).WithArgonGate(saturatedGate(t))

	err := h.Handle(t.Context(), w.change(current, "weak"))
	requireViolation(t, err, tenant.PasswordRuleMinLength, tenant.PasswordRuleUppercase, tenant.PasswordRuleDigit, tenant.PasswordRuleSymbol)

	err = h.Handle(t.Context(), w.change(current, strings.Repeat("Ab1!", 600)))
	requireViolation(t, err, tenant.PasswordRuleMaxLength)

	err = h.Handle(t.Context(), w.change(strings.Repeat("x", tenant.MaxPasswordBytes+1), "Brand-New-Passphrase-9!"))
	if !errors.Is(err, command.ErrIncorrectCurrentPassword) {
		t.Fatalf("an oversize current password: %v, want ErrIncorrectCurrentPassword without hashing", err)
	}

	// A compliant request still meets the saturated gate: the checks above are not
	// short-circuiting everything.
	err = h.Handle(t.Context(), w.change(current, "Brand-New-Passphrase-9!"))
	if !errors.Is(err, argon2.ErrBusy) {
		t.Fatalf("compliant request: %v, want ErrBusy", err)
	}
}

// Fix round item 1: a credential replacement ends the person's sessions in the
// same unit of work. (Row locks: adapters/session_locks_integration_test.go.)

// seedFamilyIn is an active session of owner in company tid.
func seedFamilyIn(t *testing.T, families *refreshtokentest.FakeRepository, owner person.ID, tid tenancy.ID) refreshtoken.FamilyID {
	t.Helper()
	pair, err := refreshmint.Mint()
	if err != nil {
		t.Fatalf("mint: %v", err)
	}
	id := refreshtoken.FamilyID(ids.NewV7().String())
	f, err := refreshtoken.NewFamily(id, refreshtoken.TokenID(ids.NewV7().String()), owner, tid, "unit", pair.Hash, 14*24*time.Hour, testNow)
	if err != nil {
		t.Fatalf("NewFamily: %v", err)
	}
	if err := families.Add(t.Context(), f); err != nil {
		t.Fatalf("families.Add: %v", err)
	}
	return id
}

func revokeReasonOf(f *refreshtoken.Family) string {
	if f == nil {
		return ""
	}
	return f.RevokeReason()
}

// After Handle returns, every family of the person in the company they changed the password of
// is revoked with the password_changed reason, the caller's included; other people's are
// untouched (another company of theirs: TestChangePassword_TouchesTheCurrentCompanysLoginOnly).
func TestChangePassword_RevokesEveryFamilyOfThePersonInTheCompany(t *testing.T) {
	t.Parallel()
	currentPlain := "correct horse battery staple"
	w := newPasswordMember(t, currentPlain)
	mine := []refreshtoken.FamilyID{seedFamilyIn(t, w.families, w.p.ID(), w.m.TenantID()), seedFamilyIn(t, w.families, w.p.ID(), w.m.TenantID())}
	other := seedFamilyIn(t, w.families, person.ID("someone-else"), w.m.TenantID())

	if err := w.plainHandler().Handle(t.Context(), w.change(currentPlain, "Tr0ub4dor&3-newly-strong-passphrase!")); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	for _, id := range mine {
		f, err := w.families.GetByID(t.Context(), id)
		if err != nil || !f.IsRevoked() || f.RevokeReason() != "password_changed" {
			t.Errorf("family %s: err %v reason %q; want revoked, password_changed", id, err, revokeReasonOf(f))
		}
	}
	if f, err := w.families.GetByID(t.Context(), other); err != nil || f.IsRevoked() {
		t.Errorf("another person's family must be untouched: err %v", err)
	}
}

// A rejected change (wrong current password) ends nothing.
func TestChangePassword_RejectedChangeRevokesNothing(t *testing.T) {
	t.Parallel()
	w := newPasswordMember(t, "real-current-pw")
	id := seedFamilyIn(t, w.families, w.p.ID(), w.m.TenantID())

	if err := w.plainHandler().Handle(t.Context(), w.change("wrong", "Tr0ub4dor&3-newly-strong-passphrase!")); !errors.Is(err, command.ErrIncorrectCurrentPassword) {
		t.Fatalf("err = %v, want ErrIncorrectCurrentPassword", err)
	}
	if f, err := w.families.GetByID(t.Context(), id); err != nil || f.IsRevoked() {
		t.Fatalf("a rejected change must not end the session: err %v", err)
	}
}

// A password change that lands between the rotation and the person read revokes
// the family in the transaction that rotates the stamp. The refresh re-reads the
// family after the person read and refuses: no token for the new stamp comes out
// of a revoked family.
func TestRefresh_FamilyRevokedAfterThePersonRead_IsRejected(t *testing.T) {
	t.Parallel()
	rig := newRefreshRig(t)
	fx := seedFullRefreshFixture(t, rig)
	rig.persons.afterGetByID = func() {
		fams, err := rig.families.ListActiveForPerson(t.Context(), fx.person.ID())
		if err != nil || len(fams) != 1 {
			t.Errorf("setup: active families = %d (%v)", len(fams), err)
			return
		}
		if err := rig.families.FakeRepository.UpdateByID(t.Context(), fams[0].ID(), func(f *refreshtoken.Family) (bool, error) {
			return true, f.Revoke("password_changed", testNow)
		}); err != nil {
			t.Errorf("setup: revoke: %v", err)
		}
	}

	res, err := rig.handler.Handle(t.Context(), command.RefreshCommand{RefreshTokenPlain: fx.plaintext})
	if !errors.Is(err, command.ErrRefreshRejected) {
		t.Fatalf("got %v, want ErrRefreshRejected", err)
	}
	if res.AccessToken != "" {
		t.Fatal("a token was minted from a family revoked after the person read")
	}
}

// A session token must be built from one state: never the permissions from before an authority
// change together with the security stamp from after it (PBI-100).

func rigNow() time.Time { return testNow }

var staleProbe = permission.IdentityPermissions.Crm.Leads.Read

func roleWithStaleProbe(t *testing.T, m *membership.Membership) *role.Role {
	t.Helper()
	r, err := role.New(role.ID(uuid.NewString()), m.TenantID(), "probe", false, role.HierarchyLevelDefault, false, testNow)
	if err != nil {
		t.Fatalf("role.New: %v", err)
	}
	if err := r.GrantPermission(permission.FromConstant(staleProbe), testNow); err != nil {
		t.Fatalf("GrantPermission: %v", err)
	}
	if err := m.AssignRole(r.ID(), testNow); err != nil {
		t.Fatalf("AssignRole: %v", err)
	}
	return r
}

// withoutRoles is the stored row after the role was taken away; the old object stays stale.
func withoutRoles(m *membership.Membership) *membership.Membership {
	return membership.UnmarshalFromDB(membership.Snapshot{
		ID: m.ID(), PersonID: m.PersonID(), TenantID: m.TenantID(), Status: m.Status(), JoinedAt: m.JoinedAt(),
	})
}

// authorityChange commits what a role revocation commits: the role gone and the login's stamp rotated.
type authorityChange struct {
	stamp person.SecurityStamp
	apply func()
}

func newAuthorityChange(t *testing.T, logins interface {
	UpdateByID(context.Context, login.Owner, func(*login.Login) (bool, error)) error
}, m *membership.Membership, replace func(*membership.Membership)) *authorityChange {
	t.Helper()
	c := &authorityChange{stamp: person.NewSecurityStamp(uuid.New())}
	done := false
	c.apply = func() {
		if done {
			return
		}
		done = true
		replace(withoutRoles(m))
		if err := logins.UpdateByID(t.Context(), login.OwnerOf(m), func(l *login.Login) (bool, error) {
			return true, l.RotateSecurityStamp("role revoked", c.stamp, testNow)
		}); err != nil {
			t.Fatalf("rotate stamp: %v", err)
		}
	}
	return c
}

func (c *authorityChange) assertConsistent(t *testing.T, stamp string, perms []string) {
	t.Helper()
	if stamp == c.stamp.String() && slices.Contains(perms, staleProbe) {
		t.Fatalf("token carries the rotated stamp with the revoked permission %s", staleProbe)
	}
}

// changeBeforeTx commits the change as the session transaction opens: after everything the handler
// read outside it, before anything it reads (and locks) inside.
type changeBeforeTx struct{ change **authorityChange }

func (u changeBeforeTx) WithinTx(ctx context.Context, _ pg.TxScope, fn func(context.Context) error) error {
	if c := *u.change; c != nil {
		c.apply()
	}
	return fn(ctx)
}

func TestLogin_AuthorityChangedDuringSignIn_TokenIsFromOneState(t *testing.T) {
	t.Parallel()
	var change *authorityChange
	rig := newLoginRigOver(t, changeBeforeTx{&change})
	p, tn := newTestPerson(t), newTenantWithSlug(t, "split-read")
	m := activeMembership(t, p, tn)
	r := roleWithStaleProbe(t, m)
	if err := rig.roles.Add(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	seedLoginCandidate(t, rig, p, m, "split-read-password")
	if err := rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatal(err)
	}
	change = newAuthorityChange(t, rig.logins, m, func(next *membership.Membership) {
		rig.router.byEmail[p.Email()] = struct {
			p *person.Person
			m *membership.Membership
		}{p: p, m: next}
	})

	res, err := rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: "split-read-password", DeviceLabel: "web"})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	claims, err := rig.issuer.Verify(res.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	change.assertConsistent(t, claims.SecurityStamp, claims.Permissions)
}

// changeAfterFirstRead commits the change once the membership has been read for the first time.
type changeAfterFirstRead struct {
	*membershiptest.FakeRepository
	change **authorityChange
}

func (r changeAfterFirstRead) GetActiveForPersonInTenant(ctx context.Context, tenantID tenancy.ID, id person.ID) (*membership.Membership, error) {
	stored, err := r.FakeRepository.GetActiveForPersonInTenant(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	// A copy, as the database hands out: a later change does not reach it.
	m := membership.UnmarshalFromDB(membership.Snapshot{
		ID: stored.ID(), PersonID: stored.PersonID(), TenantID: stored.TenantID(), Status: stored.Status(),
		JoinedAt: stored.JoinedAt(), RoleAssignments: stored.RoleAssignments(),
	})
	if c := *r.change; c != nil {
		c.apply()
	}
	return m, nil
}

func TestRefresh_AuthorityChangedDuringRefresh_TokenIsFromOneState(t *testing.T) {
	t.Parallel()
	rig := newRefreshRig(t)
	fx := seedFullRefreshFixture(t, rig)
	r := roleWithStaleProbe(t, fx.mem)
	if err := rig.roles.Add(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	// Seeded a second time: the first read hands out a copy that the change leaves stale.
	change := newAuthorityChange(t, rig.logins, fx.mem, func(*membership.Membership) {
		if err := rig.memberships.UpdateByID(t.Context(), fx.tenant.ID(), fx.mem.ID(), func(m *membership.Membership) (bool, error) {
			return true, m.RevokeRole(r.ID(), testNow)
		}); err != nil {
			t.Fatalf("revoke role: %v", err)
		}
	})
	memberships := changeAfterFirstRead{rig.memberships.FakeRepository, &change}
	handler := command.NewRefreshHandler(
		rig.families, rig.persons, rig.logins, memberships, rig.tenants,
		permissions.NewResolver(memberships, rig.roles, rigNow), rig.issuer, unlimitedAttempts{},
		rigNow, 14*24*time.Hour, 14*24*time.Hour, 0, refreshTestSuccessorKey,
		func() refreshtoken.TokenID { return refreshtoken.TokenID(uuid.NewString()) },
		fakeUoW{},
	)

	res, err := handler.Handle(t.Context(), command.RefreshCommand{RefreshTokenPlain: fx.plaintext})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	claims, err := rig.issuer.Verify(res.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	change.assertConsistent(t, claims.SecurityStamp, claims.Permissions)
}
