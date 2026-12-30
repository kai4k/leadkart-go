package crmlead_test

import (
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

const gstin27 = "27AAPFU0939F1ZV"

func patched(t *testing.T, l *crmlead.CrmLead, now time.Time, p crmlead.ProfilePatch) (bool, error) {
	t.Helper()
	return l.UpdateProfile(p, "0190a1b2-0000-7000-8000-000000000001", now)
}

func TestProfile_GSTINFillsStateAndPAN(t *testing.T) {
	t.Parallel()
	l, now := handLead(t)
	if _, err := patched(t, l, now, crmlead.ProfilePatch{StateCode: ptr("")}); err != nil {
		t.Fatal(err)
	}
	if _, err := patched(t, l, now, crmlead.ProfilePatch{GSTIN: ptr(gstin27)}); err != nil {
		t.Fatal(err)
	}
	if p := l.Profile(); p.StateCode != "27" || p.Extra.PanNumber != "AAPFU0939F" || !p.Extra.HasPan {
		t.Fatalf("state %q pan %q has %v", p.StateCode, p.Extra.PanNumber, p.Extra.HasPan)
	}
}

func TestProfile_GSTINStateMismatch(t *testing.T) {
	t.Parallel()
	l, now := handLead(t)
	before := l.Profile()
	_, err := patched(t, l, now, crmlead.ProfilePatch{GSTIN: ptr(gstin27), StateCode: ptr("29")})
	if !errors.Is(err, crmlead.ErrGSTINStateMismatch) || !errors.Is(err, crmlead.ErrInvalid) {
		t.Fatalf("err = %v, want ErrGSTINStateMismatch", err)
	}
	if l.Profile().GSTIN != before.GSTIN {
		t.Fatal("a refused edit changed the lead")
	}
}

func TestProfile_GSTINPANMismatch(t *testing.T) {
	t.Parallel()
	l, now := handLead(t)
	_, err := patched(t, l, now, crmlead.ProfilePatch{GSTIN: ptr(gstin27), StateCode: ptr("27"), PanNumber: ptr("ABCPE1234F")})
	if !errors.Is(err, crmlead.ErrGSTINPANMismatch) {
		t.Fatalf("err = %v, want ErrGSTINPANMismatch", err)
	}
}

func TestProfile_ExtraFieldsPatchAndCompare(t *testing.T) {
	t.Parallel()
	l, now := handLead(t)
	changed, err := patched(t, l, now, crmlead.ProfilePatch{Email: ptr(" buyer@example.test ")})
	if err != nil || !changed || l.Profile().Extra.Email != "buyer@example.test" {
		t.Fatalf("changed %v err %v email %q", changed, err, l.Profile().Extra.Email)
	}
	if changed, err = patched(t, l, now, crmlead.ProfilePatch{Email: ptr("buyer@example.test")}); err != nil || changed {
		t.Fatalf("same again: changed %v err %v", changed, err)
	}
	if changed, err = patched(t, l, now, crmlead.ProfilePatch{PanNumber: ptr("abcpe1234f")}); err != nil || !changed || l.Profile().Extra.PanNumber != "ABCPE1234F" {
		t.Fatalf("pan: changed %v err %v pan %q", changed, err, l.Profile().Extra.PanNumber)
	}
}

func TestProfile_RefusesAPANOrEmailThatIsNotOne(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		patch crmlead.ProfilePatch
		want  error
	}{
		"pan":       {crmlead.ProfilePatch{PanNumber: ptr("NOTAPAN")}, crmlead.ErrPANInvalid},
		"no at":     {crmlead.ProfilePatch{Email: ptr("buyer.example.test")}, crmlead.ErrEmailInvalid},
		"two at":    {crmlead.ProfilePatch{Email: ptr("a@b@c")}, crmlead.ErrEmailInvalid},
		"no domain": {crmlead.ProfilePatch{Email: ptr("buyer@")}, crmlead.ErrEmailInvalid},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l, now := handLead(t)
			if _, err := patched(t, l, now, c.patch); !errors.Is(err, c.want) {
				t.Fatalf("err = %v, want %v", err, c.want)
			}
		})
	}
}
