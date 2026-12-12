// company_session_test.go — ADR 0079 and its amendment: a person Active in several companies
// switches company while signed in. The switch opens a session in the other company and ends every
// other one (one device per login); only an Active membership of the caller whose login the
// session's sign-in proved, its stamp unchanged since, is a target.

package command_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
	"github.com/leadkart/leadkart-go/internal/identity/domain/signin"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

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
func (w twoCompanies) switchCmd(t *testing.T, from command.LoginResult, to membership.ID) command.SwitchCompanyCommand {
	t.Helper()
	claims, err := w.rig.issuer.Verify(from.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	return command.SwitchCompanyCommand{PersonID: w.person.ID(), Stamp: claims.SecurityStamp,
		CurrentFamily: refreshtoken.FamilyID(claims.FamilyID), CurrentMembership: membership.ID(claims.MembershipID), MembershipID: to}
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

// Review Focus 4: a switch to a membership of another person, to one the caller left or was
// switched off from, or to one that does not exist is refused, and no session opens.
func TestSwitchCompany_RefusesAMembershipThatIsNotYours(t *testing.T) {
	t.Parallel()
	w := newTwoCompanies(t)
	inA := w.signedInTo(t, w.mA)

	someoneElse := newPersonWithEmail(t, "someone.else@example.test", "Someone", "Else")
	theirs := activeMembership(t, someoneElse, w.b)
	seedLoginCandidate(t, w.rig, someoneElse, theirs, choicePassword)

	left := w.mB
	if err := w.rig.memberships.UpdateByID(t.Context(), w.b.ID(), left.ID(), func(m *membership.Membership) (bool, error) {
		return true, m.MarkLeft("moved on", membership.HandoverPlan{}, testNow)
	}); err != nil {
		t.Fatal(err)
	}

	for name, id := range map[string]membership.ID{
		"another person's":      theirs.ID(),
		"one the caller left":   left.ID(),
		"one that is not there": membership.ID(ids.NewV7().String()),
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
	w.rig.router.statuses = map[tenant.ID]tenant.Status{w.b.ID(): tenant.StatusSuspended}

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
	for _, id := range []membership.ID{w.mA.ID(), membership.ID(strings.ToUpper(w.mA.ID().String()))} {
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
		return true, l.RotateSecurityStamp("role_changed", testNow)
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
