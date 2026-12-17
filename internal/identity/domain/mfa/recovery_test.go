package mfa_test

import (
	"crypto/rand"
	"regexp"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa/mfatest"
)

func TestRecoveryCodes_TenDistinctWellFormed(t *testing.T) {
	t.Parallel()
	plain, keyID, hashed, err := mfa.NewRecoveryCodes(rand.Reader, mfatest.NewFakeBox("k1", "k0"))
	if err != nil {
		t.Fatal(err)
	}
	if keyID != "k1" || len(plain) != mfa.RecoveryCodeCount || len(hashed) != mfa.RecoveryCodeCount {
		t.Fatalf("set = %d codes, %d hashes under %q; want %d under the first key", len(plain), len(hashed), keyID, mfa.RecoveryCodeCount)
	}
	shape := regexp.MustCompile(`^[a-z2-7]{5}-[a-z2-7]{5}$`)
	seen := map[string]bool{}
	for _, c := range plain {
		if !shape.MatchString(c) || seen[c] {
			t.Fatalf("code %q malformed or repeated in %v", c, plain)
		}
		seen[c] = true
	}
}

// A code is spent once, however it is typed, and only by its own set.
func TestRecoveryCodes_UsedOnceWhateverTheCase(t *testing.T) {
	t.Parallel()
	box := mfatest.NewFakeBox("k1")
	plain, keyID, hashed, err := mfa.NewRecoveryCodes(rand.Reader, box)
	if err != nil {
		t.Fatal(err)
	}
	f, err := mfa.NewFactor("f", "p", "", []byte("0123456789abcdef"), box, enrolledAt)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.ReplaceRecoveryCodes(keyID, hashed, enrolledAt); err != nil {
		t.Fatal(err)
	}
	typed := " " + upper(plain[3][:5]) + " " + plain[3][6:]
	if !f.UseRecoveryCode(mfa.RecoveryCandidates(typed, box), enrolledAt) {
		t.Fatalf("%q did not match %q", typed, plain[3])
	}
	if f.UseRecoveryCode(mfa.RecoveryCandidates(plain[3], box), enrolledAt) {
		t.Fatal("a code was spent twice")
	}
	if f.RecoveryCodesLeft() != mfa.RecoveryCodeCount-1 {
		t.Fatalf("left = %d, want %d", f.RecoveryCodesLeft(), mfa.RecoveryCodeCount-1)
	}
	if err := f.ReplaceRecoveryCodes(keyID, hashed, enrolledAt.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if f.RecoveryCodesLeft() != mfa.RecoveryCodeCount {
		t.Fatalf("a replaced set leaves %d live codes, want %d", f.RecoveryCodesLeft(), mfa.RecoveryCodeCount)
	}
}

func upper(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'a' && c <= 'z' {
			b[i] = c - ('a' - 'A')
		}
	}
	return string(b)
}
