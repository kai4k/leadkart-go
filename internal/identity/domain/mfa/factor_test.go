package mfa_test

import (
	"bytes"
	"encoding/base32"
	"errors"
	"regexp"
	"testing"
	"time"

	"github.com/pquerna/otp"
	"github.com/pquerna/otp/hotp"

	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa/mfatest"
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
