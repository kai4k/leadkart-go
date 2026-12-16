package adapters_test

import (
	"bytes"
	"crypto/rand"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
)

func mfaKey(t *testing.T, id string, fill byte) adapters.MfaKey {
	t.Helper()
	return adapters.MfaKey{ID: id, Secret: bytes.Repeat([]byte{fill}, 32)}
}

func mfaBox(t *testing.T, keys ...adapters.MfaKey) *adapters.MfaSecretBox {
	t.Helper()
	box, err := adapters.NewMfaSecretBox(keys)
	if err != nil {
		t.Fatalf("NewMfaSecretBox: %v", err)
	}
	return box
}

// A secret sealed under key a opens after a rotation puts key b in front, and not once a is gone.
func TestSecretBox_OpensWithAPreviousKey(t *testing.T) {
	t.Parallel()
	a, b := mfaKey(t, "a", 1), mfaKey(t, "b", 2)
	secret := []byte("totp secret twenty b")
	keyID, ct, err := mfaBox(t, a).Seal(secret)
	if err != nil || keyID != "a" || bytes.Contains(ct, secret) {
		t.Fatalf("Seal = %q, %x, %v; want key a and no plain text", keyID, ct, err)
	}
	rotated := mfaBox(t, b, a)
	got, err := rotated.Open(keyID, ct)
	if err != nil || !bytes.Equal(got, secret) {
		t.Fatalf("after the rotation Open = %q, %v", got, err)
	}
	if id, _, _ := rotated.Seal(secret); id != "b" {
		t.Fatalf("after the rotation Seal uses %q, want the new front key b", id)
	}
	if _, err := mfaBox(t, b).Open(keyID, ct); err == nil {
		t.Fatal("a secret opened once its key left the keyring")
	}
	ct[len(ct)-1] ^= 1
	if _, err := rotated.Open(keyID, ct); err == nil {
		t.Fatal("a forged ciphertext opened")
	}
}

// F-S4: codes issued under key a keep verifying after the keyring becomes b,a (once each); once a is
// gone they do not.
func TestRecoveryCodes_VerifyAfterKeyRotation(t *testing.T) {
	t.Parallel()
	a, b := mfaKey(t, "a", 1), mfaKey(t, "b", 2)
	plain, keyID, hashed, err := mfa.NewRecoveryCodes(rand.Reader, mfaBox(t, a))
	if err != nil || keyID != "a" {
		t.Fatalf("NewRecoveryCodes: %q, %v", keyID, err)
	}
	factor := func() *mfa.Factor {
		f, err := mfa.NewFactor("f", "p", "", []byte("0123456789abcdef"), enrolledAtForBox)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.ReplaceRecoveryCodes(keyID, hashed, enrolledAtForBox); err != nil {
			t.Fatal(err)
		}
		return f
	}

	rotated, f := mfaBox(t, b, a), factor()
	if !f.UseRecoveryCode(mfa.RecoveryCandidates(plain[0], rotated), enrolledAtForBox) {
		t.Fatal("a code issued under a does not verify under b,a")
	}
	if f.UseRecoveryCode(mfa.RecoveryCandidates(plain[0], rotated), enrolledAtForBox) {
		t.Fatal("a code verified twice")
	}
	if factor().UseRecoveryCode(mfa.RecoveryCandidates(plain[1], mfaBox(t, b)), enrolledAtForBox) {
		t.Fatal("a code verified once its key left the keyring")
	}
}

func TestSecretBox_RefusesAShortOrRepeatedKey(t *testing.T) {
	t.Parallel()
	for name, keys := range map[string][]adapters.MfaKey{
		"none":     nil,
		"short":    {{ID: "a", Secret: []byte("short")}},
		"repeated": {mfaKey(t, "a", 1), mfaKey(t, "a", 2)},
		"no id":    {mfaKey(t, "", 1)},
	} {
		if _, err := adapters.NewMfaSecretBox(keys); err == nil {
			t.Errorf("%s: NewMfaSecretBox accepted %v", name, keys)
		}
	}
}

var enrolledAtForBox = time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
