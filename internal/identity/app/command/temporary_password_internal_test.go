package command

import (
	"strings"
	"testing"
	"unicode"
)

// A temporary password never starts with a character a spreadsheet reads as a formula
// (= + - @): the web's one-time CSV would have to prefix it and corrupt it (review I-1).
func TestNewTemporaryPassword_StartsWithALetterOrDigit(t *testing.T) {
	t.Parallel()
	for range 10000 {
		pw, err := newTemporaryPassword(0)
		if err != nil {
			t.Fatalf("newTemporaryPassword: %v", err)
		}
		if first := rune(pw[0]); !unicode.IsLetter(first) && !unicode.IsDigit(first) {
			t.Fatalf("%q starts with %q, want a letter or digit", pw, first)
		}
	}
}

func TestNewTemporaryPassword_KeepsItsStrength(t *testing.T) {
	t.Parallel()
	all := strings.Join(temporaryPasswordAlphabets[:], "")
	for range 2000 {
		pw, err := newTemporaryPassword(20)
		if err != nil {
			t.Fatalf("newTemporaryPassword: %v", err)
		}
		if len(pw) != 20 {
			t.Fatalf("length %d, want 20", len(pw))
		}
		for _, alphabet := range temporaryPasswordAlphabets {
			if !strings.ContainsAny(pw, alphabet) {
				t.Fatalf("%q misses a class of %q", pw, alphabet)
			}
		}
		if strings.Trim(pw, all) != "" {
			t.Fatalf("%q has a character outside the alphabet", pw)
		}
	}
	if pw, _ := newTemporaryPassword(0); len(pw) != minTemporaryPasswordLength {
		t.Fatalf("default length %d, want %d", len(pw), minTemporaryPasswordLength)
	}
}
