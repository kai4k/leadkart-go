package command_test

import (
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/domain/refreshtoken"
)

// One device at a time (owner decision 2026-11-29): "1 person can login from 1 device
// at a time only. If he tries to sign in from other device sign out from other one."
// A sign-in makes its family the person's one session and revokes every other family
// of the person with reason session_replaced; the last sign-in wins.
func TestLogin_ASignInEndsThePersonsOtherSession(t *testing.T) {
	t.Parallel()
	rig := newLoginRig(t)
	const plain = "correct horse battery staple"
	p := newTestPerson(t)
	tn := newTenantWithSlug(t, "acme")
	seedLoginCandidate(t, rig, p, activeMembership(t, p, tn), plain)
	if err := rig.tenants.Add(t.Context(), tn); err != nil {
		t.Fatal(err)
	}
	signIn := func(device string) string {
		t.Helper()
		res, err := rig.handler.Handle(t.Context(), command.LoginCommand{Email: p.Email(), Password: plain, DeviceLabel: device})
		if err != nil {
			t.Fatalf("sign in on %s: %v", device, err)
		}
		claims, err := rig.issuer.Verify(res.AccessToken)
		if err != nil {
			t.Fatal(err)
		}
		return claims.FamilyID
	}

	laptop := signIn("laptop")
	if got := currentSession(t, rig, p.ID()); got != person.SessionID(laptop) {
		t.Fatalf("after the first sign-in the current session is %q, want the laptop's %q", got, laptop)
	}
	phone := signIn("phone")
	if got := currentSession(t, rig, p.ID()); got != person.SessionID(phone) {
		t.Fatalf("after the second sign-in the current session is %q, want the phone's %q", got, phone)
	}

	active, err := rig.families.ListActiveForPerson(t.Context(), p.ID())
	if err != nil {
		t.Fatal(err)
	}
	if len(active) != 1 || active[0].ID().String() != phone {
		t.Fatalf("%d active families, want only the phone's", len(active))
	}
	ended, err := rig.families.GetByID(t.Context(), refreshtoken.FamilyID(laptop))
	if err != nil {
		t.Fatal(err)
	}
	if !ended.IsRevoked() || ended.RevokeReason() != refreshtoken.RevokeReasonSessionReplaced {
		t.Fatalf("the laptop's family: revoked=%v reason=%q, want revoked as %q", ended.IsRevoked(), ended.RevokeReason(), refreshtoken.RevokeReasonSessionReplaced)
	}
}

func currentSession(t *testing.T, rig wiredLoginRig, id person.ID) person.SessionID {
	t.Helper()
	p, err := rig.persons.GetByID(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return onlySession(t, p)
}

// onlySession is the person's one current session (a person signed in to one company), zero when
// they have none; more than one fails the test.
func onlySession(t *testing.T, p *person.Person) person.SessionID {
	t.Helper()
	all := p.Sessions()
	if len(all) > 1 {
		t.Fatalf("the person has %d current sessions (%v), want at most one", len(all), all)
	}
	for _, s := range all {
		return s
	}
	return ""
}
