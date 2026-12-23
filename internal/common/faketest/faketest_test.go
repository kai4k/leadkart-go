package faketest

import (
	"regexp"
	"strings"
	"testing"
)

func TestToken_IsEightCharactersAndDiffersPerTest(t *testing.T) {
	t.Parallel()
	a, b := New(t), New(t)
	if len(a.Token()) != 8 {
		t.Errorf("Token() = %q, want 8 characters", a.Token())
	}
	if a.Token() == b.Token() {
		t.Errorf("two testers share the token %q: a unique constraint would collide", a.Token())
	}
}

func TestLabelAndEmail_CarryTheToken(t *testing.T) {
	t.Parallel()
	f := New(t)
	if got, want := f.Label("navratna"), "navratna-"+f.Token()+"-1"; got != want {
		t.Errorf("Label() = %q, want %q", got, want)
	}
	if got, want := f.Email("admin"), "admin-"+f.Token()+"-2@e2e.test"; got != want {
		t.Errorf("Email() = %q, want %q", got, want)
	}
	// One test draws the same label twice (two members under one prefix): the address
	// must differ, or the second insert collides on the unique index.
	if f.Email("admin") == f.Email("admin") {
		t.Error("two addresses from one label are equal")
	}
}

// The default policy is eight characters over four classes, and a tenant may
// raise the floor; the generator must clear the strictest of them.
func TestPassword_SatisfiesFourClassesAndTheFloor(t *testing.T) {
	t.Parallel()
	f := New(t)
	for range 50 {
		p := f.Password()
		if len([]rune(p)) < 12 {
			t.Fatalf("Password() = %q, shorter than the floor a tenant may store", p)
		}
		var upper, lower, digit, symbol bool
		for _, r := range p {
			switch {
			case r >= 'A' && r <= 'Z':
				upper = true
			case r >= 'a' && r <= 'z':
				lower = true
			case r >= '0' && r <= '9':
				digit = true
			case r == ' ':
				t.Fatalf("Password() = %q holds a space, which is not a symbol", p)
			default:
				symbol = true
			}
		}
		if !upper || !lower || !digit || !symbol {
			t.Fatalf("Password() = %q misses a class: upper=%v lower=%v digit=%v symbol=%v", p, upper, lower, digit, symbol)
		}
	}
}

func TestMobile_IsAnIndianNumberDistinctPerCall(t *testing.T) {
	t.Parallel()
	f := New(t)
	shape := regexp.MustCompile(`^[6-9][0-9]{9}$`)
	seen := map[string]bool{}
	for range 200 {
		m := f.Mobile()
		if !shape.MatchString(m) {
			t.Fatalf("Mobile() = %q, want ten digits starting 6-9", m)
		}
		if seen[m] {
			t.Fatalf("Mobile() repeated %q: uq_memberships_tenant_mobile would refuse the second member", m)
		}
		seen[m] = true
	}
}

// Values must not repeat across runs: the test database holds the previous run's
// rows, so a fixed value is a collision waiting to happen.
func TestGenerators_DoNotRepeatAcrossFakers(t *testing.T) {
	t.Parallel()
	a, b := New(t), New(t)
	if a.Mobile() == b.Mobile() {
		t.Error("two testers drew the same mobile number")
	}
	if strings.EqualFold(a.FirstName(), "") {
		t.Error("FirstName() is empty")
	}
}

func TestMobileE164_IsTheMobileWithTheCountryCode(t *testing.T) {
	t.Parallel()
	f := New(t)
	if got := f.MobileE164(); len(got) != 13 || got[:3] != "+91" {
		t.Fatalf("MobileE164 = %q, want +91 and ten digits", got)
	}
}
