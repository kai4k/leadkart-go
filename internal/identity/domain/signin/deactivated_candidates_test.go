package signin_test

import (
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/domain/signin"
)

func candidate(slug string, active bool) signin.Candidate {
	return signin.Candidate{Company: signin.Company{Slug: slug}, Active: active}
}

func TestSwitchedOff_OnlyInactiveMatchesAreSwitchedOff(t *testing.T) {
	t.Parallel()
	active, inactive, off := signin.SwitchedOff([]signin.Candidate{candidate("a", false), candidate("b", false)})
	if !off || len(active) != 0 || len(inactive) != 2 {
		t.Fatalf("got active=%d inactive=%d off=%v, want 0, 2, true", len(active), len(inactive), off)
	}
}

func TestSwitchedOff_AnActiveMatchWins(t *testing.T) {
	t.Parallel()
	active, inactive, off := signin.SwitchedOff([]signin.Candidate{candidate("a", false), candidate("b", true)})
	if off || len(active) != 1 || active[0].Company.Slug != "b" || len(inactive) != 1 {
		t.Fatalf("got active=%v inactive=%v off=%v, want b active and not switched off", active, inactive, off)
	}
}

func TestSwitchedOff_NoMatchIsNotSwitchedOff(t *testing.T) {
	t.Parallel()
	if _, _, off := signin.SwitchedOff(nil); off {
		t.Fatal("no matched login is a wrong password, not a switched-off answer")
	}
}
