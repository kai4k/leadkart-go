package command_test

import (
	"errors"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
)

// The device a sign-in elsewhere ended: its family was revoked as session_replaced, so
// its refresh answers ErrRefreshRejected together with ErrSessionReplaced (the BFF
// says why), and mints nothing.
func TestRefresh_ASessionEndedBySignInElsewhereAnswersSessionReplaced(t *testing.T) {
	t.Parallel()
	rig := newRefreshRig(t)
	fx := seedFullRefreshFixture(t, rig)
	fam, err := rig.families.GetByTokenHash(t.Context(), refreshmintHashOf(t, fx.plaintext))
	if err != nil {
		t.Fatal(err)
	}
	signInElsewhere(t, rig, fx)
	if err := rig.families.UpdateByID(t.Context(), fam.ID(), func(f *refreshtoken.Family) (bool, error) {
		return true, f.Revoke(refreshtoken.RevokeReasonSessionReplaced, testNow)
	}); err != nil {
		t.Fatal(err)
	}

	res, err := rig.handler.Handle(t.Context(), command.RefreshCommand{RefreshTokenPlain: fx.plaintext})
	if !errors.Is(err, command.ErrRefreshRejected) || !errors.Is(err, command.ErrSessionReplaced) {
		t.Fatalf("err = %v (token %q), want ErrRefreshRejected and ErrSessionReplaced", err, res.AccessToken)
	}
}

// ADR 0079 (review T7 M1): a session a company switch ended answers like one a sign-in
// elsewhere ended (the switch's new session replaced it): ErrSessionReplaced, the same reason the
// access token of that session already gets from authn.
func TestRefresh_ASessionEndedByACompanySwitchAnswersSessionReplaced(t *testing.T) {
	t.Parallel()
	rig := newRefreshRig(t)
	fx := seedFullRefreshFixture(t, rig)
	fam, err := rig.families.GetByTokenHash(t.Context(), refreshmintHashOf(t, fx.plaintext))
	if err != nil {
		t.Fatal(err)
	}
	signInElsewhere(t, rig, fx)
	if err := rig.families.UpdateByID(t.Context(), fam.ID(), func(f *refreshtoken.Family) (bool, error) {
		return true, f.Revoke(refreshtoken.RevokeReasonCompanySwitched, testNow)
	}); err != nil {
		t.Fatal(err)
	}

	res, err := rig.handler.Handle(t.Context(), command.RefreshCommand{RefreshTokenPlain: fx.plaintext})
	if !errors.Is(err, command.ErrRefreshRejected) || !errors.Is(err, command.ErrSessionReplaced) {
		t.Fatalf("err = %v (token %q), want ErrRefreshRejected and ErrSessionReplaced", err, res.AccessToken)
	}
}

// A family that is not the person's current session (a sign-in elsewhere committed
// while this refresh ran, or a session from before the column existed) is ended as
// replaced at its refresh, and no token is minted for it.
func TestRefresh_AFamilyThatIsNotTheCurrentSessionIsEndedAsReplaced(t *testing.T) {
	t.Parallel()
	rig := newRefreshRig(t)
	fx := seedFullRefreshFixture(t, rig)
	fam, err := rig.families.GetByTokenHash(t.Context(), refreshmintHashOf(t, fx.plaintext))
	if err != nil {
		t.Fatal(err)
	}
	signInElsewhere(t, rig, fx)

	res, err := rig.handler.Handle(t.Context(), command.RefreshCommand{RefreshTokenPlain: fx.plaintext})
	if !errors.Is(err, command.ErrRefreshRejected) || !errors.Is(err, command.ErrSessionReplaced) {
		t.Fatalf("err = %v (token %q), want ErrRefreshRejected and ErrSessionReplaced", err, res.AccessToken)
	}
	got, err := rig.families.GetByID(t.Context(), fam.ID())
	if err != nil {
		t.Fatal(err)
	}
	if !got.IsRevoked() || got.RevokeReason() != refreshtoken.RevokeReasonSessionReplaced {
		t.Fatalf("family revoked=%v reason=%q, want revoked as session_replaced", got.IsRevoked(), got.RevokeReason())
	}
}

// The refreshed token of the current session names that session, like the login's.
func TestRefresh_TheTokenNamesTheCurrentSession(t *testing.T) {
	t.Parallel()
	rig := newRefreshRig(t)
	fx := seedFullRefreshFixture(t, rig)
	res, err := rig.handler.Handle(t.Context(), command.RefreshCommand{RefreshTokenPlain: fx.plaintext})
	if err != nil {
		t.Fatal(err)
	}
	claims, err := rig.issuer.Verify(res.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	p, err := rig.persons.GetByID(t.Context(), fx.person.ID())
	if err != nil {
		t.Fatal(err)
	}
	if claims.FamilyID == "" || person.SessionID(claims.FamilyID) != onlySession(t, p) {
		t.Fatalf("family_id %q, want the current session %q", claims.FamilyID, onlySession(t, p))
	}
}

// signInElsewhere makes a new session the current one of the fixture's login, as a
// sign-in on another device does.
func signInElsewhere(t *testing.T, rig *refreshRig, fx refreshFixture) {
	t.Helper()
	startSessionIn(t, rig, fx.person.ID(), person.SessionCompany{TenantID: fx.tenant.ID().String(), MembershipID: fx.mem.ID().String()})
}

func startSessionIn(t *testing.T, rig *refreshRig, id person.ID, in person.SessionCompany) {
	t.Helper()
	if err := rig.persons.UpdateByID(t.Context(), id, func(p *person.Person) (bool, error) {
		return true, p.StartSession(person.SessionID(ids.NewV7().String()), in, testNow)
	}); err != nil {
		t.Fatal(err)
	}
}

// One device per login (fix round 1, I1): a session the same person opened in another
// company leaves this one current, and its refresh succeeds.
func TestRefresh_ASessionInAnotherCompanyLeavesThisOneCurrent(t *testing.T) {
	t.Parallel()
	rig := newRefreshRig(t)
	fx := seedFullRefreshFixture(t, rig)
	startSessionIn(t, rig, fx.person.ID(), person.SessionCompany{TenantID: ids.NewV7().String(), MembershipID: ids.NewV7().String()})

	if _, err := rig.handler.Handle(t.Context(), command.RefreshCommand{RefreshTokenPlain: fx.plaintext}); err != nil {
		t.Fatalf("refresh after a sign-in in another company = %v, want success", err)
	}
}
