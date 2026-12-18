package jwt

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
)

// The device token (ADR 0079 amendment, the known browser; OWASP "device cookie"): a random 128-bit
// device id plus an HMAC over the version, the normalised email, the device id and the time it was
// issued. It proves one thing: this browser signed in as this email before. It never replaces the
// password, the second step or a permission check, and a missing, malformed, expired, foreign-email
// or badly signed token is simply an unknown browser ([Issuer.VerifyDeviceToken] answers false, with
// no reason). The token is a secret: it is never logged, traced, audited or put in an error.
//
// Its two keys are each derived for their use alone (as the MFA challenge's binding is): the signing secret
// signs the token, and the lockout key (the phantom counter's, which rotates rarely) makes the digest the
// server keys a device by, so a rotation of the JWT keys moves neither a count nor a lock.

// DeviceTokenTTL is how long a device token is valid; every full sign-in renews it.
const DeviceTokenTTL = 180 * 24 * time.Hour

const (
	deviceTokenVersion  = "v1"
	deviceSignLabel     = "leadkart device token v1"
	deviceDigestLabel   = "leadkart device digest v1"
	deviceTokenMaxBytes = 160 // a real token is about 90; refused before any work
	deviceIDBytes       = 16
	// The exact encoded lengths of the id (16 bytes) and the MAC (32 bytes), unpadded: base64 Strict still skips CR
	// and LF, so only the length makes a part's spelling unique (review F7 fix wave 1, N3).
	deviceIDChars  = 22
	deviceSigChars = 43
	// deviceSkew is how far in the future an issue time may be (clock drift between replicas).
	deviceSkew = 5 * time.Minute
)

// DeviceID is a browser's random id: 128 bits.
type DeviceID [deviceIDBytes]byte

// derivedKey is the key of one use, derived from secret: HMAC-SHA-256(secret, label).
func derivedKey(secret []byte, label string) []byte {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(label))
	return mac.Sum(nil)
}

func deviceSignature(secret []byte, addr email.Address, id DeviceID, issuedAt int64) []byte {
	mac := hmac.New(sha256.New, derivedKey(secret, deviceSignLabel))
	_, _ = fmt.Fprintf(mac, "%s\x00%s\x00", deviceTokenVersion, addr.String())
	mac.Write(id[:])
	_, _ = fmt.Fprintf(mac, "\x00%d", issuedAt)
	return mac.Sum(nil)
}

// NewDeviceID is a fresh random device id.
func NewDeviceID() (DeviceID, error) {
	var id DeviceID
	if _, err := rand.Read(id[:]); err != nil {
		return DeviceID{}, fmt.Errorf("jwt: device id: %w", err)
	}
	return id, nil
}

// IssueDeviceToken signs the device token of id for addr, issued now, valid [DeviceTokenTTL]. A
// full sign-in answers one for a new browser and renews the one a known browser sent (same id).
func (i *Issuer) IssueDeviceToken(addr email.Address, id DeviceID) string {
	at := i.now().Unix()
	enc := base64.RawURLEncoding
	return strings.Join([]string{
		deviceTokenVersion,
		enc.EncodeToString(id[:]),
		strconv.FormatInt(at, 10),
		enc.EncodeToString(deviceSignature(i.current.Secret, addr, id, at)),
	}, ".")
}

// plainDecimal reports whether s is one plain decimal of 1 to 12 digits with no sign and no leading zero
// (a unix time in seconds; 12 digits reach past the year 33000): the one spelling [Issuer.IssueDeviceToken]
// writes.
func plainDecimal(s string) bool {
	if len(s) == 0 || len(s) > 12 || s[0] == '0' {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// VerifyDeviceToken answers the device id token proves for addr, and false for anything else: no
// token, a malformed or oversized one, one signed by no key of the rotation window, for another
// address, issued in the future or more than [DeviceTokenTTL] ago. The answer carries no reason, and
// every refusal costs what a verified token does (the same MACs), so no case is told from another.
func (i *Issuer) VerifyDeviceToken(addr email.Address, token string) (DeviceID, bool) {
	var id DeviceID
	var sig []byte
	var at int64
	// The size is checked before the token is split, and every part is parsed strictly, so exactly one
	// spelling of a token is accepted (review M4).
	var parts []string
	if len(token) <= deviceTokenMaxBytes {
		parts = strings.Split(token, ".")
	}
	ok := len(parts) == 4 && parts[0] == deviceTokenVersion && plainDecimal(parts[2]) &&
		len(parts[1]) == deviceIDChars && len(parts[3]) == deviceSigChars
	if ok {
		enc := base64.RawURLEncoding.Strict()
		raw, err1 := enc.DecodeString(parts[1])
		var err2 error
		at, err2 = strconv.ParseInt(parts[2], 10, 64)
		var err3 error
		sig, err3 = enc.DecodeString(parts[3])
		ok = err1 == nil && err2 == nil && err3 == nil && len(raw) == deviceIDBytes
		copy(id[:], raw)
	}
	signed := false
	for _, k := range i.keys() {
		match := hmac.Equal(sig, deviceSignature(k.Secret, addr, id, at))
		signed = signed || (ok && match)
	}
	now := i.now()
	issued := time.Unix(at, 0)
	live := !issued.After(now.Add(deviceSkew)) && now.Sub(issued) <= DeviceTokenTTL
	if !signed || !live {
		return DeviceID{}, false
	}
	return id, true
}

// UseDeviceDigestKey sets the secret the known browsers' digest is keyed by: the lockout key, the secret of
// the phantom counter (review M2). A rotation of the JWT signing key then neither restarts any browser's
// count nor frees a thief's locked row; only a rotation of the lockout key does, as it does the phantom
// counter's. Wiring calls it once, before the first request; without it the current signing secret keys
// the digest (tests, and a development run with no lockout key, as the phantom counter falls back).
func (i *Issuer) UseDeviceDigestKey(secret []byte) { i.digestSecret = secret }

// DeviceDigest is the keyed digest the counters key the browser id by (the id itself is never
// stored), under a key derived from the lockout key for this use alone ([Issuer.UseDeviceDigestKey]).
func (i *Issuer) DeviceDigest(id DeviceID) login.DeviceDigest {
	secret := i.digestSecret
	if len(secret) == 0 {
		secret = i.current.Secret
	}
	mac := hmac.New(sha256.New, derivedKey(secret, deviceDigestLabel))
	mac.Write(id[:])
	var d login.DeviceDigest
	copy(d[:], mac.Sum(nil))
	return d
}

// keys is the current signing key and the rotation window's, current first.
func (i *Issuer) keys() []SigningKey {
	return append([]SigningKey{i.current}, i.previous...)
}
