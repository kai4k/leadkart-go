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
	signInElsewhere(t, rig, fx.person.ID())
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
	signInElsewhere(t, rig, fx.person.ID())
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
	signInElsewhere(t, rig, fx.person.ID())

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
	if claims.FamilyID == "" || person.SessionID(claims.FamilyID) != p.CurrentSession() {
		t.Fatalf("family_id %q, want the current session %q", claims.FamilyID, p.CurrentSession())
	}
}

// signInElsewhere makes a new session the person's current one, as a sign-in on another
// device does.
func signInElsewhere(t *testing.T, rig *refreshRig, id person.ID) {
	t.Helper()
	if err := rig.persons.UpdateByID(t.Context(), id, func(p *person.Person) (bool, error) {
		return true, p.StartSession(person.SessionID(ids.NewV7().String()), person.SessionCompany{TenantID: ids.NewV7().String(), MembershipID: ids.NewV7().String()}, testNow)
	}); err != nil {
		t.Fatal(err)
	}
}
