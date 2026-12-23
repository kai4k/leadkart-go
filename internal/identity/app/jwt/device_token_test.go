package jwt_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"strconv"
	"strings"
	"testing"
	"time"
)

func addr(t *testing.T, s string) email.Address {
	t.Helper()
	a, err := email.New(s)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func newDevice(t *testing.T) jwt.DeviceID {
	t.Helper()
	id, err := jwt.NewDeviceID()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// A token proves "this browser signed in as this email before" and nothing else: it verifies for the
// address it was issued for, answers the device id, and for no other address.
func TestDeviceToken_VerifiesForItsOwnEmailOnly(t *testing.T) {
	t.Parallel()
	iss := issuerWithSecret(t, "k1", hex32a, challengeNow)
	id := newDevice(t)
	tok := iss.IssueDeviceToken(addr(t, "owner@example.test"), id)

	if got, ok := iss.VerifyDeviceToken(addr(t, "Owner@Example.test"), tok); !ok || got != id {
		t.Fatalf("own address (another spelling): ok=%v id match=%v", ok, got == id)
	}
	if _, ok := iss.VerifyDeviceToken(addr(t, "someone-else@example.test"), tok); ok {
		t.Fatal("a token of another email verified")
	}
}

func TestDeviceToken_TamperedMalformedOrExpiredIsAnUnknownBrowser(t *testing.T) {
	t.Parallel()
	iss := issuerWithSecret(t, "k1", hex32a, challengeNow)
	a := addr(t, "owner@example.test")
	id := newDevice(t)
	good := iss.IssueDeviceToken(a, id)
	parts := strings.Split(good, ".")

	flip := func(s string) string { // change the first character, keep the alphabet
		if s[0] == 'A' {
			return "B" + s[1:]
		}
		return "A" + s[1:]
	}
	other := newDevice(t)
	swappedID := strings.Join([]string{parts[0], base64.RawURLEncoding.EncodeToString(other[:]), parts[2], parts[3]}, ".")
	cases := map[string]string{
		"empty":             "",
		"garbage":           "not-a-token",
		"too long":          good + strings.Repeat("x", 200),
		"wrong version":     "v2." + strings.Join(parts[1:], "."),
		"missing part":      strings.Join(parts[:3], "."),
		"extra part":        good + ".x",
		"tampered mac":      strings.Join([]string{parts[0], parts[1], parts[2], flip(parts[3])}, "."),
		"swapped device id": swappedID,
		"moved issue time":  strings.Join([]string{parts[0], parts[1], strconv.FormatInt(challengeNow.Add(time.Hour).Unix(), 10), parts[3]}, "."),
		"short id":          strings.Join([]string{parts[0], parts[1][:10], parts[2], parts[3]}, "."),
		"non-numeric time":  strings.Join([]string{parts[0], parts[1], "soon", parts[3]}, "."),
		"short mac":         strings.Join([]string{parts[0], parts[1], parts[2], parts[3][:10]}, "."),
	}
	for name, tok := range cases {
		if _, ok := iss.VerifyDeviceToken(a, tok); ok {
			t.Errorf("%s: verified", name)
		}
	}
	if _, ok := issuerWithSecret(t, "k2", hex32b, challengeNow).VerifyDeviceToken(a, good); ok {
		t.Error("a token signed by a key this issuer does not hold verified")
	}
}

func TestDeviceToken_ExpiresAfter180DaysAndRefusesTheFuture(t *testing.T) {
	t.Parallel()
	a := addr(t, "owner@example.test")
	id := newDevice(t)
	tok := issuerWithSecret(t, "k1", hex32a, challengeNow).IssueDeviceToken(a, id)

	at := func(d time.Duration) *jwt.Issuer { return issuerWithSecret(t, "k1", hex32a, challengeNow.Add(d)) }
	if _, ok := at(jwt.DeviceTokenTTL).VerifyDeviceToken(a, tok); !ok {
		t.Error("a token exactly 180 days old is refused")
	}
	if _, ok := at(jwt.DeviceTokenTTL+time.Second).VerifyDeviceToken(a, tok); ok {
		t.Error("a token older than 180 days verified")
	}
	if _, ok := at(-time.Hour).VerifyDeviceToken(a, tok); ok {
		t.Error("a token issued in the future verified")
	}
	if got := jwt.DeviceTokenTTL; got != 180*24*time.Hour {
		t.Errorf("DeviceTokenTTL = %v, want 180 days", got)
	}
}

// A signing-key rotation keeps the browsers known: the token signed by the previous key verifies while
// the key is in the window, and is renewed under the current one.
func TestDeviceToken_SurvivesKeyRotation(t *testing.T) {
	t.Parallel()
	a := addr(t, "owner@example.test")
	id := newDevice(t)
	old := issuerWithSecret(t, "k1", hex32a, challengeNow)
	tok := old.IssueDeviceToken(a, id)

	rotated, err := jwt.NewIssuer(jwt.SigningKey{KeyID: "k2", Secret: []byte(hex32b)},
		[]jwt.SigningKey{{KeyID: "k1", Secret: []byte(hex32a)}}, fixedClock(challengeNow.Add(time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	got, ok := rotated.VerifyDeviceToken(a, tok)
	if !ok || got != id {
		t.Fatalf("the previous key's token: ok=%v", ok)
	}
	if _, ok := rotated.VerifyDeviceToken(a, rotated.IssueDeviceToken(a, id)); !ok {
		t.Fatal("the renewed token does not verify")
	}
}

// The token's signing key and the digest's key are each derived for their use alone: neither is the
// signing secret, the MFA challenge's key, or each other's (extends the MFA binding's key-separation
// test).
func TestDeviceToken_KeysAreDerivedForTheirUseAlone(t *testing.T) {
	t.Parallel()
	iss := issuerWithSecret(t, "k1", hex32a, challengeNow)
	a := addr(t, "owner@example.test")
	id := newDevice(t)
	tok := iss.IssueDeviceToken(a, id)
	parts := strings.Split(tok, ".")

	derive := func(label string) []byte {
		m := hmac.New(sha256.New, []byte(hex32a))
		m.Write([]byte(label))
		return m.Sum(nil)
	}
	mac := func(key []byte, msg ...any) string {
		m := hmac.New(sha256.New, key)
		for _, p := range msg {
			switch v := p.(type) {
			case []byte:
				m.Write(v)
			default:
				_, _ = fmt.Fprint(m, v)
			}
		}
		return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
	}
	signed := func(key []byte) string {
		return mac(key, "v1\x00", a.String(), "\x00", id[:], "\x00", parts[2])
	}
	signKey, digestKey, mfaKey := derive("leadkart device token v1"), derive("leadkart device digest v1"), derive("leadkart mfa challenge binding v1")
	if parts[3] != signed(signKey) {
		t.Fatalf("the signature is not under the key derived for the token")
	}
	for name, k := range map[string][]byte{"the signing secret itself": []byte(hex32a), "the digest key": digestKey, "the MFA binding key": mfaKey} {
		if parts[3] == signed(k) {
			t.Errorf("the signature is also valid under %s", name)
		}
	}
	d := iss.DeviceDigest(id)
	if got := base64.RawURLEncoding.EncodeToString(d[:]); got != mac(digestKey, id[:]) {
		t.Fatalf("the digest is not under the key derived for it")
	}
	if got := base64.RawURLEncoding.EncodeToString(d[:]); got == mac([]byte(hex32a), id[:]) || got == mac(signKey, id[:]) {
		t.Errorf("the digest is keyed by the signing secret or the token's key")
	}
}

// The digest is stable for a device, differs between devices, and never holds the id.
func TestDeviceDigest_IsStablePerDeviceAndNeverTheID(t *testing.T) {
	t.Parallel()
	iss := issuerWithSecret(t, "k1", hex32a, challengeNow)
	a, b := newDevice(t), newDevice(t)
	first, again := iss.DeviceDigest(a), iss.DeviceDigest(a)
	if first != again {
		t.Error("one device, two digests")
	}
	if iss.DeviceDigest(a) == iss.DeviceDigest(b) {
		t.Error("two devices share a digest")
	}
	d := iss.DeviceDigest(a)
	if strings.Contains(string(d[:]), string(a[:])) {
		t.Error("the digest holds the id")
	}
}

// The digest is keyed by the lockout key, the way the phantom counter is (review M2), not by the signing
// secret: a rotation of the signing key never restarts a browser's count or ends a thief's lock, and the
// lockout key is what a rotation of the counters means.
func TestDeviceDigest_FollowsTheLockoutKeyNotTheSigningSecret(t *testing.T) {
	t.Parallel()
	const lockoutA, lockoutB = "lockout-key-a-0123456789abcdef!!", "lockout-key-b-0123456789abcdef!!"
	id := newDevice(t)
	first := issuerWithSecret(t, "k1", hex32a, challengeNow)
	first.UseDeviceDigestKey([]byte(lockoutA))
	rotated := issuerWithSecret(t, "k2", hex32b, challengeNow)
	rotated.UseDeviceDigestKey([]byte(lockoutA))
	if first.DeviceDigest(id) != rotated.DeviceDigest(id) {
		t.Error("a signing-key rotation moved the digest")
	}
	moved := issuerWithSecret(t, "k1", hex32a, challengeNow)
	moved.UseDeviceDigestKey([]byte(lockoutB))
	if first.DeviceDigest(id) == moved.DeviceDigest(id) {
		t.Error("a lockout-key rotation left the digest")
	}
	m := hmac.New(sha256.New, []byte(lockoutA))
	m.Write([]byte("leadkart device digest v1"))
	want := hmac.New(sha256.New, m.Sum(nil))
	want.Write(id[:])
	if d := first.DeviceDigest(id); string(d[:]) != string(want.Sum(nil)) {
		t.Error("the digest is not under the key derived from the lockout key for this use")
	}
}

// Exactly one spelling of a token is accepted (review M4): a time with a sign or leading zeros, and a base64
// part whose unused trailing bits are not zero, decode to the same values as the canonical token but are no
// token; a header longer than a token can be is refused before it is split.
func TestDeviceToken_ExactlyOneSpellingIsAccepted(t *testing.T) {
	t.Parallel()
	iss := issuerWithSecret(t, "k1", hex32a, challengeNow)
	a := addr(t, "owner@example.test")
	id := newDevice(t)
	valid := iss.IssueDeviceToken(a, id)
	if _, ok := iss.VerifyDeviceToken(a, valid); !ok {
		t.Fatal("the canonical token does not verify")
	}
	parts := strings.Split(valid, ".")
	// bumped is part p with its last base64 character's lowest bit set: the same bytes, other trailing bits.
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	bumped := func(p string) string {
		i := strings.IndexByte(alphabet, p[len(p)-1])
		return p[:len(p)-1] + string(alphabet[i|1])
	}
	join := func(p1, p2, p3 string) string { return strings.Join([]string{parts[0], p1, p2, p3}, ".") }
	cases := map[string]string{
		"a plus sign on the time":         join(parts[1], "+"+parts[2], parts[3]),
		"a leading zero on the time":      join(parts[1], "0"+parts[2], parts[3]),
		"a negative time":                 join(parts[1], "-"+parts[2], parts[3]),
		"a time in exponent form":         join(parts[1], parts[2]+"e0", parts[3]),
		"trailing bits set on the id":     join(bumped(parts[1]), parts[2], parts[3]),
		"trailing bits set on the MAC":    join(parts[1], parts[2], bumped(parts[3])),
		"padding on the id":               join(parts[1]+"==", parts[2], parts[3]),
		"a standard-alphabet MAC":         join(parts[1], parts[2], strings.NewReplacer("-", "+", "_", "/").Replace(parts[3])+"x"),
		"a longer token than any is real": valid + strings.Repeat("0", 200),
		"an LF inside the id":             join(parts[1][:4]+"\n"+parts[1][4:], parts[2], parts[3]),
		"a CR inside the MAC":             join(parts[1], parts[2], parts[3][:4]+"\r"+parts[3][4:]),
	}
	for name, token := range cases {
		if token == valid {
			continue // the MAC had no URL-alphabet characters to change: nothing to refuse
		}
		if _, ok := iss.VerifyDeviceToken(a, token); ok {
			t.Errorf("%s: the token verified", name)
		}
	}
	// The time must be a plain decimal of at most twelve digits, never zero.
	for _, at := range []string{"", "0", "00", "1" + strings.Repeat("0", 12)} {
		if _, ok := iss.VerifyDeviceToken(a, join(parts[1], at, parts[3])); ok {
			t.Errorf("time %q: the token verified", at)
		}
	}
}

// Review of F7 fix wave 1, M4 and N3: base64 Strict still skips CR and LF, so a token with a newline inside its id or
// MAC is a second spelling that verifies.
func TestDeviceToken_ANewlineInsideAPartIsAnotherSpelling(t *testing.T) {
	t.Parallel()
	iss := issuerWithSecret(t, "k1", hex32a, challengeNow)
	a := addr(t, "owner@example.test")
	valid := iss.IssueDeviceToken(a, newDevice(t))
	parts := strings.Split(valid, ".")
	for name, token := range map[string]string{
		"LF in the id":  strings.Join([]string{parts[0], parts[1][:4] + "\n" + parts[1][4:], parts[2], parts[3]}, "."),
		"CR in the MAC": strings.Join([]string{parts[0], parts[1], parts[2], parts[3][:4] + "\r" + parts[3][4:]}, "."),
	} {
		if _, ok := iss.VerifyDeviceToken(a, token); ok {
			t.Errorf("%s: a second spelling verified", name)
		}
	}
}
