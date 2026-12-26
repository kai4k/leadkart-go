package mfa_test

import (
	"bytes"
	"crypto/rand"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa/mfatest"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/pquerna/otp"
	"github.com/pquerna/otp/hotp"
	"log/slog"
	"regexp"
	"strings"
	"testing"
	"time"
)

var (
	testSecret = []byte("0123456789abcdefghij") // 20 bytes
	enrolledAt = time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	testBox    = mfatest.NewFakeBox("k1")
)

// codeAt is the code an authenticator shows at t.
func codeAt(t *testing.T, at time.Time) string {
	t.Helper()
	step := uint64(at.Unix() / int64(mfa.Period/time.Second)) //nolint:gosec // a positive Unix time
	code, err := hotp.GenerateCodeCustom(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(testSecret), step,
		hotp.ValidateOpts{Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1})
	if err != nil {
		t.Fatal(err)
	}
	return code
}

func confirmed(t *testing.T) *mfa.Factor {
	t.Helper()
	f, err := mfa.NewFactor("0190a000-0000-7000-8000-00000000f001", "0190a000-0000-7000-8000-00000000f002", "jti-1", testSecret, testBox, enrolledAt)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Confirm(codeAt(t, enrolledAt), testBox, enrolledAt); err != nil {
		t.Fatalf("Confirm: %v", err)
	}
	return f
}

func TestFactor_ConfirmThenVerifyWithinSkew(t *testing.T) {
	t.Parallel()
	f := confirmed(t)
	if !f.IsConfirmed() {
		t.Fatal("a confirmed factor reads unconfirmed")
	}
	now := enrolledAt.Add(5 * time.Minute)
	for _, tc := range []struct {
		name string
		at   time.Time
	}{
		{"the step before", now.Add(-mfa.Period)},
		{"this step", now},
		{"the step after", now.Add(mfa.Period)},
	} {
		g := confirmed(t)
		if err := g.Verify(codeAt(t, tc.at), testBox, now); err != nil {
			t.Errorf("%s: Verify = %v, want accepted", tc.name, err)
		}
	}
	if err := f.Verify("12345", testBox, now); !errors.Is(err, mfa.ErrCodeInvalid) {
		t.Errorf("a five-digit code: %v, want ErrCodeInvalid", err)
	}
}

func TestFactor_VerifyRefusesAStepAlreadyUsed(t *testing.T) {
	t.Parallel()
	f := confirmed(t)
	now := enrolledAt.Add(time.Hour)
	if err := f.Verify(codeAt(t, now), testBox, now); err != nil {
		t.Fatalf("first use: %v", err)
	}
	if err := f.Verify(codeAt(t, now), testBox, now); !errors.Is(err, mfa.ErrCodeInvalid) {
		t.Fatalf("the same code again: %v, want ErrCodeInvalid", err)
	}
	if err := f.Verify(codeAt(t, now.Add(-mfa.Period)), testBox, now); !errors.Is(err, mfa.ErrCodeInvalid) {
		t.Fatalf("an earlier step after a later one: %v, want ErrCodeInvalid", err)
	}
	if err := f.Verify(codeAt(t, now.Add(mfa.Period)), testBox, now.Add(mfa.Period)); err != nil {
		t.Fatalf("the next step: %v", err)
	}
	if err := f.Verify(codeAt(t, enrolledAt), testBox, enrolledAt); !errors.Is(err, mfa.ErrCodeInvalid) {
		t.Fatalf("the confirmation's own step: %v, want ErrCodeInvalid", err)
	}
}

func TestFactor_VerifyRefusesTwoStepsAway(t *testing.T) {
	t.Parallel()
	f := confirmed(t)
	now := enrolledAt.Add(time.Hour)
	for _, at := range []time.Time{now.Add(-2 * mfa.Period), now.Add(2 * mfa.Period)} {
		if err := f.Verify(codeAt(t, at), testBox, now); !errors.Is(err, mfa.ErrCodeInvalid) {
			t.Errorf("a code two steps from now (%v): %v, want ErrCodeInvalid", at, err)
		}
	}
}

func TestFactor_RevokedVerifiesNothing(t *testing.T) {
	t.Parallel()
	f := confirmed(t)
	box := mfatest.NewFakeBox("a")
	plain, keyID, hashed, err := mfa.NewRecoveryCodes(bytes.NewReader(bytes.Repeat([]byte{7, 3, 9, 1, 30, 22, 5, 8, 11, 2, 19}, 40)), box)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.ReplaceRecoveryCodes(keyID, hashed, enrolledAt); err != nil {
		t.Fatal(err)
	}
	now := enrolledAt.Add(time.Hour)
	if err := f.Revoke("lost phone, reset by support", "0190a000-0000-7000-8000-00000000f003", now); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if err := f.Verify(codeAt(t, now), testBox, now); !errors.Is(err, mfa.ErrRevoked) {
		t.Fatalf("Verify on a revoked factor: %v, want ErrRevoked", err)
	}
	if f.UseRecoveryCode(mfa.RecoveryCandidates(plain[0], box), now) {
		t.Fatal("a revoked factor spent a recovery code")
	}
	if f.RecoveryCodesLeft() != 0 {
		t.Fatalf("a revoked factor has %d recovery codes left, want 0", f.RecoveryCodesLeft())
	}
	if err := f.Revoke("again", "x", now); !errors.Is(err, mfa.ErrRevoked) {
		t.Fatalf("a second Revoke: %v, want ErrRevoked", err)
	}
}

func TestFactor_OTPAuthURINamesLeadKart(t *testing.T) {
	t.Parallel()
	got := mfa.OTPAuthURI("asha@example.test", testSecret)
	if !regexp.MustCompile(`^otpauth://totp/LeadKart:asha@example\.test\?algorithm=SHA1&digits=6&issuer=LeadKart&period=30&secret=[A-Z2-7]+$`).MatchString(got) {
		t.Fatalf("OTPAuthURI = %s", got)
	}
}

// Round 5, F2: an operator command on the server ends a factor with no person to name: the revocation says
// why and leaves who empty, and [mfa.Factor.Revoke] still refuses to leave it out.
func TestFactor_RevokeOnServerNamesNobody(t *testing.T) {
	t.Parallel()
	now := enrolledAt.Add(time.Hour)
	f := confirmed(t)
	if err := f.Revoke("lost phone", "", now); !errors.Is(err, mfa.ErrInvalidFactor) {
		t.Fatalf("a revocation by nobody: %v, want ErrInvalidFactor", err)
	}
	if err := f.RevokeOnServer(" ", now); !errors.Is(err, mfa.ErrInvalidFactor) {
		t.Fatalf("a revocation for no reason: %v, want ErrInvalidFactor", err)
	}
	if err := f.RevokeOnServer("lost phone", now); err != nil || !f.IsRevoked() || f.RevokedBy() != "" || f.RevokeReason() != "lost phone" {
		t.Fatalf("RevokeOnServer: %v, revoked %t by %q for %q", err, f.IsRevoked(), f.RevokedBy(), f.RevokeReason())
	}
	if err := f.RevokeOnServer("again", now); !errors.Is(err, mfa.ErrRevoked) {
		t.Fatalf("a second one: %v, want ErrRevoked", err)
	}
}

// Review sec1 I2: the secret is opened only to check a code. A factor whose key is gone still
// revokes and counts its codes; only a code check fails, with its own error.
func TestFactor_LostKeyStillRevokes(t *testing.T) {
	t.Parallel()
	f := confirmed(t)
	keyID, sealed := f.SealedSecret()
	lost := mfa.UnmarshalFactorFromDB(mfa.FactorRecord{
		ID: f.ID(), PersonID: f.PersonID(), KeyID: keyID, SealedSecret: sealed,
		CreatedAt: f.CreatedAt(), ConfirmedAt: f.ConfirmedAt(), Codes: f.RecoveryCodes(),
	})
	gone := mfatest.NewFakeBox("k2") // k1 dropped from the keyring
	if err := lost.Verify(codeAt(t, enrolledAt.Add(time.Minute)), gone, enrolledAt.Add(time.Minute)); !errors.Is(err, mfa.ErrSecretUnreadable) {
		t.Fatalf("a code against a lost key: %v, want ErrSecretUnreadable", err)
	}
	if err := lost.Revoke("lost phone", f.PersonID(), enrolledAt.Add(time.Hour)); err != nil || !lost.IsRevoked() {
		t.Fatalf("Revoke without the key: %v (revoked %v)", err, lost.IsRevoked())
	}
}

// Review sec1 M3: the sealed secret is bound to its factor and person, so a ciphertext copied onto
// another factor's row does not open there.
func TestFactor_SealIsBoundToTheFactorAndPerson(t *testing.T) {
	t.Parallel()
	box := mfatest.NewFakeBox("k1")
	a, err := mfa.NewFactor("0190a000-0000-7000-8000-00000000a001", "0190a000-0000-7000-8000-00000000a002", "", testSecret, box, enrolledAt)
	if err != nil {
		t.Fatal(err)
	}
	keyID, sealed := a.SealedSecret()
	if bytes.Contains(sealed, testSecret) || keyID == "" {
		t.Fatal("sealed without a key id")
	}
	for name, rec := range map[string]mfa.FactorRecord{
		"another factor": {ID: "0190a000-0000-7000-8000-00000000b001", PersonID: a.PersonID()},
		"another person": {ID: a.ID(), PersonID: "0190a000-0000-7000-8000-00000000b002"},
	} {
		rec.KeyID, rec.SealedSecret, rec.CreatedAt = keyID, sealed, enrolledAt
		moved := mfa.UnmarshalFactorFromDB(rec)
		if _, err := moved.OpenSecret(box); !errors.Is(err, mfa.ErrSecretUnreadable) {
			t.Errorf("%s: %v, want ErrSecretUnreadable", name, err)
		}
	}
	if got, err := a.OpenSecret(box); err != nil || !bytes.Equal(got, testSecret) {
		t.Fatalf("its own factor: %v", err)
	}
}

// Review sec1 I2: a factor sealed under an older key is sealed again under the front key, and still
// verifies; one already under the front key is left alone.
func TestFactor_ResealMovesToTheFrontKey(t *testing.T) {
	t.Parallel()
	f := confirmed(t)
	rotated := mfatest.NewFakeBox("k2", "k1")
	moved, err := f.Reseal(rotated)
	if err != nil || !moved {
		t.Fatalf("Reseal = %v, %v; want moved", moved, err)
	}
	if keyID, _ := f.SealedSecret(); keyID != "k2" {
		t.Fatalf("key id %q after reseal, want k2", keyID)
	}
	if again, err := f.Reseal(rotated); err != nil || again {
		t.Fatalf("a second Reseal = %v, %v; want nothing to do", again, err)
	}
	if err := f.Verify(codeAt(t, enrolledAt.Add(time.Minute)), mfatest.NewFakeBox("k2"), enrolledAt.Add(time.Minute)); err != nil {
		t.Fatalf("Verify under the new key alone: %v", err)
	}
}

// Review sec1 M4: no print or log form of a factor carries its secret or a code's HMAC.
func TestFactor_NeverPrintsItsSecret(t *testing.T) {
	t.Parallel()
	f := confirmed(t)
	plain, keyID, hashed, err := mfa.NewRecoveryCodes(rand.Reader, mfatest.NewFakeBox("k1"))
	if err != nil || len(plain) != mfa.RecoveryCodeCount {
		t.Fatal(err)
	}
	if err := f.ReplaceRecoveryCodes(keyID, hashed, enrolledAt); err != nil {
		t.Fatal(err)
	}
	_, sealed := f.SealedSecret()
	var logged bytes.Buffer
	slog.New(slog.NewJSONHandler(&logged, nil)).Info("factor", "f", f, "code", f.RecoveryCodes()[0])
	outs := map[string]string{
		"%v": fmt.Sprintf("%v", f), "%+v": fmt.Sprintf("%+v", f), "%#v": fmt.Sprintf("%#v", f), "%s": fmt.Sprintf("%s", f),
		"%x": fmt.Sprintf("%x", f), "code %+v": fmt.Sprintf("%+v %#v", f.RecoveryCodes()[0], f.RecoveryCodes()), "slog": logged.String(),
	}
	for name, out := range outs {
		for _, leak := range []string{string(testSecret), mfa.EncodeSecret(testSecret), hex.EncodeToString(testSecret),
			string(sealed), hex.EncodeToString(sealed), hex.EncodeToString(hashed[0]), fmt.Sprintf("%d", hashed[0])} {
			if strings.Contains(out, leak) {
				t.Errorf("%s prints the secret or a code: %s", name, out)
			}
		}
		if !strings.Contains(out, string(f.ID())) && name != "code %+v" {
			t.Errorf("%s does not name the factor: %s", name, out)
		}
	}
}

// Review sec2 I-3: consecutive second-factor locks double from the base, capped at a day.
func TestCodeLockFor_DoublesPerConsecutiveLockCappedAtADay(t *testing.T) {
	t.Parallel()
	base := 15 * time.Minute
	for streak, want := range []time.Duration{15 * time.Minute, 30 * time.Minute, time.Hour, 2 * time.Hour, 4 * time.Hour,
		8 * time.Hour, 16 * time.Hour, 24 * time.Hour, 24 * time.Hour} {
		if got := mfa.CodeLockFor(base, streak); got != want {
			t.Errorf("CodeLockFor(15m, %d) = %v, want %v", streak, got, want)
		}
	}
	if got := mfa.CodeLockFor(base, 400); got != mfa.MaxCodeLock {
		t.Errorf("a long streak: %v, want the cap", got)
	}
}

// Round 2 item 11: the factor, its codes and a stored record redact in every printer, MarshalText
// included (slog is banned in the domain; a JSON log line goes through MarshalText).
func TestMfaHolders_RedactInEveryPrinter(t *testing.T) {
	t.Parallel()
	f := confirmed(t)
	plain, keyID, hashed, err := mfa.NewRecoveryCodes(rand.Reader, mfatest.NewFakeBox("k1"))
	if err != nil || len(plain) != mfa.RecoveryCodeCount {
		t.Fatal(err)
	}
	if err := f.ReplaceRecoveryCodes(keyID, hashed, enrolledAt); err != nil {
		t.Fatal(err)
	}
	_, sealed := f.SealedSecret()
	leaks := []string{string(testSecret), mfa.EncodeSecret(testSecret), hex.EncodeToString(testSecret), fmt.Sprintf("%d", testSecret),
		string(sealed), hex.EncodeToString(sealed), fmt.Sprintf("%d", sealed), hex.EncodeToString(hashed[0]), fmt.Sprintf("%d", hashed[0])}
	for _, p := range identitytest.RedactionProblems(f, string(f.ID()), leaks...) {
		t.Error(p)
	}
	for _, p := range identitytest.RedactionProblems(f.RecoveryCodes()[0], "mfa.RecoveryCode", leaks...) {
		t.Error(p)
	}
	record := mfa.FactorRecord{ID: f.ID(), PersonID: f.PersonID(), KeyID: "k1", SealedSecret: sealed, Codes: f.RecoveryCodes()}
	for _, p := range identitytest.RedactionProblems(record, string(f.ID()), leaks...) {
		t.Error(p)
	}
	for _, p := range identitytest.RedactionProblems(&record, string(f.ID()), leaks...) {
		t.Error(p)
	}
}
