package passwordpolicy_test

import (
	"slices"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/domain/passwordpolicy"
)

// The forms a common password is compared on: decorations at either end, digits and
// symbols inside, leetspeak and a doubled word are undone (review PSR-M2). Spaces are
// never removed, so a passphrase keeps its own shape.
func TestBases_UndoesTheCommonDecorations(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]string{
		"Password@123":       "password", // trailing
		"@123Password":       "password", // leading
		"123Welcome!":        "welcome",
		"Pass@word1":         "password", // infix
		"P@ssw0rd1!":         "password", // leetspeak
		"PasswordPassword1!": "password", // doubled
		"Ram-Ram-2026":       "ram",
	} {
		if got := passwordpolicy.Bases(raw); !slices.Contains(got, want) {
			t.Errorf("Bases(%q) = %q, want it to hold %q", raw, got, want)
		}
	}
	if got := passwordpolicy.Bases("correct horse battery staple"); slices.Contains(got, "correcthorsebatterystaple") {
		t.Errorf("Bases collapsed a passphrase's spaces: %q", got)
	}
}

// NIST SP 800-63B §5.1.1.2 context-specific words: a password built on the person's
// own name or email is refused (review PSR-M2); one that only contains it is not.
func TestBuiltOn_ThePersonsOwnNameOrEmail(t *testing.T) {
	t.Parallel()
	about := []string{"aman.verma@ravipharma.in", "Aman", "Verma"}
	for _, raw := range []string{"Aman@123", "Verma#2026", "AmanVerma1!", "VermaAman@1", "Ravipharma@2026", "4m4n@123", "@1Aman"} {
		if !passwordpolicy.BuiltOn(raw, about...) {
			t.Errorf("BuiltOn(%q) = false, want true (the person's own name or email)", raw)
		}
	}
	for _, raw := range []string{"Amandla-Sunrise-42", "Tulip-Fog-2026", "Aman and the river 7", "Correct-Horse-Battery-9!"} {
		if passwordpolicy.BuiltOn(raw, about...) {
			t.Errorf("BuiltOn(%q) = true, want false (only contains, or unrelated)", raw)
		}
	}
	if passwordpolicy.BuiltOn("Al@12345", "al@x.in", "Al", "") {
		t.Error("a context word shorter than three letters refused a password")
	}
}
