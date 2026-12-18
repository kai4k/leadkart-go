package jwt_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
)

const challengedPerson = "12345678-1234-1234-1234-123456789012"

var challengeNow = time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)

func challengeToken(t *testing.T, iss *jwt.Issuer, stamp string, opened int) string {
	t.Helper()
	tok, _, err := iss.IssueMfaChallenge(jwt.MfaChallengeArgs{
		PersonID: challengedPerson, SecurityStamp: stamp, Opened: opened, Offered: []string{"m-1"}, DeviceLabel: "unit",
	})
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// payloadOf is what anyone who holds a token reads of it, with no key.
func payloadOf(t *testing.T, token string) map[string]any {
	t.Helper()
	raw, err := base64.RawURLEncoding.DecodeString(strings.Split(token, ".")[1])
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// Round 5, F1a: the holder of a password reads the token they are given. It names neither the sessions the
// person opened nor the stamps of their logins, and two tokens of the same person cannot be compared: their
// binding differs whether or not anything changed between them, so a right code the person gave (which takes
// the count of wrong codes back to zero) does not show.
func TestMfaChallenge_TheTokenTellsNothingThatChangesWithASignIn(t *testing.T) {
	t.Parallel()
	iss := issuerWithSecret(t, "k1", hex32a, challengeNow)
	first, unchanged, signedIn := payloadOf(t, challengeToken(t, iss, "stamp-1", 3)),
		payloadOf(t, challengeToken(t, iss, "stamp-1", 3)), payloadOf(t, challengeToken(t, iss, "stamp-1", 4))
	want := []string{"aud", "bound", "device_label", "exp", "iat", "iss", "jti", "offered", "purpose", "sub"}
	if got := slices.Sorted(maps.Keys(first)); !slices.Equal(got, want) {
		t.Fatalf("the token shows %v, want only %v", got, want)
	}
	if first["bound"] == unchanged["bound"] || first["bound"] == signedIn["bound"] {
		t.Fatalf("bindings %v, %v, %v: want each token's its own", first["bound"], unchanged["bound"], signedIn["bound"])
	}
	for _, k := range []string{"aud", "device_label", "exp", "iat", "iss", "offered", "purpose", "sub"} {
		a, _ := json.Marshal(first[k])
		b, _ := json.Marshal(signedIn[k])
		if string(a) != string(b) {
			t.Errorf("%s changed from %s to %s when the person signed in", k, a, b)
		}
	}
}

// The binding still kills a challenge once the person signed in or a login's stamp moved, also for a token
// signed by a key of the rotation window; claims no token was verified for are never current.
func TestMfaChallengeCurrent_OnlyForTheStampAndSessionsItWasIssuedAgainst(t *testing.T) {
	t.Parallel()
	old := issuerWithSecret(t, "k0", hex32b, challengeNow)
	rotated, err := jwt.NewIssuer(jwt.SigningKey{KeyID: "k1", Secret: []byte(hex32a)}, []jwt.SigningKey{{KeyID: "k0", Secret: []byte(hex32b)}}, fixedClock(challengeNow))
	if err != nil {
		t.Fatal(err)
	}
	for name, signer := range map[string]*jwt.Issuer{"the current key": rotated, "a key of the rotation window": old} {
		c, err := rotated.VerifyMfaChallenge(challengeToken(t, signer, "stamp-1", 3))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !rotated.MfaChallengeCurrent(c, "stamp-1", 3) {
			t.Errorf("%s: an unchanged challenge is not current", name)
		}
		if rotated.MfaChallengeCurrent(c, "stamp-1", 4) || rotated.MfaChallengeCurrent(c, "stamp-2", 3) {
			t.Errorf("%s: a challenge is current after a sign-in or a changed login", name)
		}
	}
	if rotated.MfaChallengeCurrent(jwt.MfaChallengeClaims{}, "stamp-1", 3) {
		t.Error("claims of no verified token are current")
	}
}

// The binding's key is derived for this use alone: an HMAC under the signing secret itself would put a second
// use on the key that signs every access token.
func TestMfaChallenge_TheBindingIsNotKeyedByTheSigningSecretItself(t *testing.T) {
	t.Parallel()
	iss := issuerWithSecret(t, "k1", hex32a, challengeNow)
	c, err := iss.VerifyMfaChallenge(challengeToken(t, iss, "stamp-1", 3))
	if err != nil {
		t.Fatal(err)
	}
	digest := func(key []byte) string {
		mac := hmac.New(sha256.New, key)
		_, _ = fmt.Fprintf(mac, "%s\x00%s\x00%d", c.ID, "stamp-1", 3)
		return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	}
	derive := hmac.New(sha256.New, []byte(hex32a))
	derive.Write([]byte("leadkart mfa challenge binding v1"))
	if c.Bound != digest(derive.Sum(nil)) || c.Bound == digest([]byte(hex32a)) {
		t.Fatalf("bound %q, want the digest under the derived key", c.Bound)
	}
}

// A challenge never carries the browser's digest, readable or not (review M1): its mark is a MAC under the
// challenge's own id that only the server can check against a digest, so two challenges of one browser
// share nothing; a challenge of an unknown browser carries none.
func TestMfaChallenge_CarriesNoReadableDigestOfTheKnownBrowser(t *testing.T) {
	t.Parallel()
	iss := issuerWithSecret(t, "k1", hex32a, challengeNow)
	id := newDevice(t)
	digest := iss.DeviceDigest(id)
	args := jwt.MfaChallengeArgs{PersonID: challengedPerson, SecurityStamp: "s", Offered: []string{"m-1"}, DeviceLabel: "unit", Device: &digest}
	tok, _, err := iss.IssueMfaChallenge(args)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := iss.VerifyMfaChallenge(tok)
	if err != nil {
		t.Fatal(err)
	}
	if !claims.HasDevice() || !iss.MfaChallengeDevice(claims, digest) {
		t.Fatal("the challenge is not bound to its browser")
	}
	if iss.MfaChallengeDevice(claims, iss.DeviceDigest(newDevice(t))) {
		t.Fatal("the challenge is bound to another browser's digest too")
	}
	payload := string(payloadBytes(t, tok))
	for name, secret := range map[string]string{
		"the device id": base64.RawURLEncoding.EncodeToString(id[:]), "the digest": base64.RawURLEncoding.EncodeToString(digest[:]),
		"the digest in hex": hex.EncodeToString(digest[:]),
	} {
		if strings.Contains(payload, secret) {
			t.Fatalf("the challenge's payload carries %s", name)
		}
	}
	// Another challenge of the same browser shares no mark with the first.
	again, _, err := iss.IssueMfaChallenge(args)
	if err != nil {
		t.Fatal(err)
	}
	c2, err := iss.VerifyMfaChallenge(again)
	if err != nil {
		t.Fatal(err)
	}
	if c2.Device == claims.Device {
		t.Fatal("two challenges of one browser carry the same mark: a stable identifier")
	}

	args.Device = nil
	bare, _, err := iss.IssueMfaChallenge(args)
	if err != nil {
		t.Fatal(err)
	}
	c3, err := iss.VerifyMfaChallenge(bare)
	if err != nil {
		t.Fatal(err)
	}
	if c3.HasDevice() || iss.MfaChallengeDevice(c3, digest) {
		t.Fatal("an unknown browser's challenge is bound to a browser")
	}
}

func payloadBytes(t *testing.T, token string) []byte {
	t.Helper()
	raw, err := base64.RawURLEncoding.DecodeString(strings.Split(token, ".")[1])
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
