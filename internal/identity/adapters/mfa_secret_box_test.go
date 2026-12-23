package adapters_test

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/mfa"
	"github.com/leadkart/leadkart-go/internal/identity/domain/person"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"log/slog"
	"strings"
	"testing"
	"time"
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
	secret, aad := []byte("totp secret twenty b"), []byte("factor-1|person-1")
	keyID, ct, err := mfaBox(t, a).Seal(secret, aad)
	if err != nil || keyID != "a" || bytes.Contains(ct, secret) {
		t.Fatalf("Seal = %q, %x, %v; want key a and no plain text", keyID, ct, err)
	}
	rotated := mfaBox(t, b, a)
	got, err := rotated.Open(keyID, ct, aad)
	if err != nil || !bytes.Equal(got, secret) {
		t.Fatalf("after the rotation Open = %q, %v", got, err)
	}
	if id, _, _ := rotated.Seal(secret, aad); id != "b" {
		t.Fatalf("after the rotation Seal uses %q, want the new front key b", id)
	}
	if _, err := mfaBox(t, b).Open(keyID, ct, aad); err == nil {
		t.Fatal("a secret opened once its key left the keyring")
	}
	ct[len(ct)-1] ^= 1
	if _, err := rotated.Open(keyID, ct, aad); err == nil {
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
		f, err := mfa.NewFactor("f", "p", "", []byte("0123456789abcdef"), mfaBox(t, a), enrolledAtForBox)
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

// Review sec1 M3: the additional data binds the key id and the factor's own context, so a ciphertext
// moved to another factor or person, or relabelled with another key id, does not open.
func TestSecretBox_BindsKeyAndContext(t *testing.T) {
	t.Parallel()
	a, b := mfaKey(t, "a", 1), mfaKey(t, "b", 1) // the same key bytes under two ids
	box := mfaBox(t, a, b)
	keyID, ct, err := box.Seal([]byte("totp secret twenty b"), []byte("factor-1|person-1"))
	if err != nil {
		t.Fatal(err)
	}
	for name, open := range map[string]func() ([]byte, error){
		"another factor": func() ([]byte, error) { return box.Open(keyID, ct, []byte("factor-2|person-1")) },
		"another person": func() ([]byte, error) { return box.Open(keyID, ct, []byte("factor-1|person-2")) },
		"another key id": func() ([]byte, error) { return box.Open("b", ct, []byte("factor-1|person-1")) },
	} {
		if _, err := open(); err == nil {
			t.Errorf("%s: opened", name)
		}
	}
	if box.FrontKeyID() != "a" {
		t.Fatalf("FrontKeyID %q, want a", box.FrontKeyID())
	}
}

// Round 2 item 11: a keyring entry and the box over it never print a key, in any printer.
func TestMfaKeyring_RedactsInEveryPrinter(t *testing.T) {
	t.Parallel()
	key := mfaKey(t, "k1", 7)
	leaks := []string{string(key.Secret), fmt.Sprintf("%d", key.Secret), hex.EncodeToString(key.Secret), "7 7 7", "map["}
	for _, p := range identitytest.RedactionProblems(key, "k1", leaks...) {
		t.Error(p)
	}
	for _, p := range identitytest.RedactionProblems(mfaBox(t, key, mfaKey(t, "k0", 9)), "k1", leaks...) {
		t.Error(p)
	}
}

// Fix round 13, item 9: a failed stamp eviction is counted every time and logged at
// most once per 30 seconds; it used to be discarded.
func TestPersonRepository_FailedStampEvictionIsCountedAndLogRateLimited(t *testing.T) {
	t.Parallel()
	reader := metric.NewManualReader()
	provider := metric.NewMeterProvider(metric.WithReader(reader))
	var buf strings.Builder
	repo := adapters.NewPersonRepository(nil, nil).
		WithEvictionTelemetry(slog.New(slog.NewTextHandler(&buf, nil)), provider.Meter("test"))

	ctx := t.Context()
	id := person.ID("11111111-1111-1111-1111-111111111111")
	boom := errors.New("redis: connection refused")
	t0 := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	repo.ReportEvictFailureForTest(ctx, id, boom, t0)
	repo.ReportEvictFailureForTest(ctx, id, boom, t0.Add(10*time.Second)) // inside the quiet period
	repo.ReportEvictFailureForTest(ctx, id, boom, t0.Add(31*time.Second)) // after it

	if n := strings.Count(buf.String(), "level=WARN"); n != 2 {
		t.Fatalf("%d WARN lines for 3 failures 0 s, 10 s and 31 s apart, want 2:\n%s", n, buf.String())
	}
	if !strings.Contains(buf.String(), "redis: connection refused") || !strings.Contains(buf.String(), id.String()) {
		t.Fatalf("the line must carry the person and the cause:\n%s", buf.String())
	}

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(ctx, &rm); err != nil {
		t.Fatal(err)
	}
	var total int64
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != "leadkart.identity.stamp_evict_failures" {
				continue
			}
			for _, dp := range m.Data.(metricdata.Sum[int64]).DataPoints {
				total += dp.Value
			}
		}
	}
	if total != 3 {
		t.Fatalf("leadkart.identity.stamp_evict_failures = %d, want 3 (every failure counts)", total)
	}
}
