package jwt

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"time"

	jwtv5 "github.com/golang-jwt/jwt/v5"

	"github.com/leadkart/leadkart-go/internal/identity/domain/login"
)

// MfaChallengeAudienceClaim is the audience of an MFA challenge token: the answer to a right
// password of a person who must give a second factor (or enrol one) before the sign-in goes on
// (production lane Task 14). Its own audience, so it is never an access token and an access token
// is never a challenge.
const MfaChallengeAudienceClaim = "leadkart-mfa"

// MfaChallengePurpose is the challenge's purpose claim.
const MfaChallengePurpose = "mfa"

// MfaChallengeTTL is how long a challenge token lives.
const MfaChallengeTTL = 5 * time.Minute

// MfaChallengeClaims is what a challenge carries: the person (sub), the memberships the password proved
// whose companies' members may sign in (Offered), whether the person enrols a factor (Enrol), the
// sign-in's device label, and Bound: what [Issuer.MfaChallengeCurrent] checks, the fingerprint of the
// offered logins' stamps read under the lock that verified the password and the number of sessions the
// person ever opened then (a session opened since, this challenge's own included, kills it).
//
// Anyone who holds the token reads its payload, and someone with the password alone holds one. So the
// stamps and the number of sessions are only in Bound, a keyed digest of them and this token's own id: a
// plain value, or a digest two tokens share, would show when the person signed in, which is when their
// count of wrong codes went back to zero (round 5, F1a). It never carries a company choice: the factor is
// asked first (spec "Two-step sign-in: order and modes").
type MfaChallengeClaims struct {
	jwtv5.RegisteredClaims

	Purpose     string   `json:"purpose"`
	Bound       string   `json:"bound"`
	Offered     []string `json:"offered"`
	Enrol       bool     `json:"enrol,omitzero"`
	DeviceLabel string   `json:"device_label,omitzero"`
	// Device marks that the password step counted on a known browser's rows (empty: on the logins' own):
	// a MAC of the browser's digest under this challenge's own id, never the digest (a readable claim of a
	// stable browser identifier). The second step presents the browser's token again and the server maps
	// the mark back ([Issuer.MfaChallengeDevice]).
	Device string `json:"device,omitzero"`

	// kid names the signing key of the verified token, whose secret keys Bound too.
	kid string
}

// MfaChallengeCurrent reports whether challenge c, as [Issuer.VerifyMfaChallenge] answered it, was issued
// against stamp and opened: neither moved since. Constant time.
func (i *Issuer) MfaChallengeCurrent(c MfaChallengeClaims, stamp string, opened int) bool {
	secret, ok := i.secretOf(c.kid)
	return ok && hmac.Equal([]byte(c.Bound), []byte(mfaChallengeBinding(secret, c.ID, stamp, opened)))
}

// mfaChallengeBinding is the digest of stamp and opened in challenge jti, under a key derived from the
// signing secret for this use alone.
func mfaChallengeBinding(secret []byte, jti, stamp string, opened int) string {
	derive := hmac.New(sha256.New, secret)
	derive.Write([]byte("leadkart mfa challenge binding v1"))
	mac := hmac.New(sha256.New, derive.Sum(nil))
	_, _ = fmt.Fprintf(mac, "%s\x00%s\x00%d", jti, stamp, opened)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// MfaChallengeArgs is what [Issuer.IssueMfaChallenge] binds; see [MfaChallengeClaims].
type MfaChallengeArgs struct {
	PersonID      string
	SecurityStamp string
	Opened        int
	Offered       []string
	Enrol         bool
	DeviceLabel   string
	// Device is the known browser the password was counted on, when it was one.
	Device *login.DeviceDigest
}

// IssueMfaChallenge mints a challenge token ([MfaChallengeTTL]) and answers it and its expiry.
func (i *Issuer) IssueMfaChallenge(a MfaChallengeArgs) (token string, expiresAt time.Time, err error) {
	if a.PersonID == "" || a.SecurityStamp == "" || a.Opened < 0 || len(a.Offered) == 0 {
		return "", time.Time{}, errors.New("jwt: an MFA challenge needs a person, a stamp and a company")
	}
	jti, err := newJTI()
	if err != nil {
		return "", time.Time{}, err
	}
	now := i.now()
	expiresAt = now.Add(MfaChallengeTTL)
	claims := MfaChallengeClaims{
		RegisteredClaims: jwtv5.RegisteredClaims{
			Issuer:    IssuerClaim,
			Audience:  jwtv5.ClaimStrings{MfaChallengeAudienceClaim},
			Subject:   a.PersonID,
			ID:        jti,
			IssuedAt:  jwtv5.NewNumericDate(now),
			ExpiresAt: jwtv5.NewNumericDate(expiresAt),
		},
		Purpose: MfaChallengePurpose, Bound: mfaChallengeBinding(i.current.Secret, jti, a.SecurityStamp, a.Opened),
		Offered: a.Offered, Enrol: a.Enrol, DeviceLabel: a.DeviceLabel, Device: mfaChallengeDeviceMark(i.current.Secret, jti, a.Device),
	}
	tok := jwtv5.NewWithClaims(jwtv5.SigningMethodHS256, claims)
	tok.Header["kid"] = i.current.KeyID
	signed, err := tok.SignedString(i.current.Secret)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("jwt: sign MFA challenge: %w", err)
	}
	return signed, expiresAt.UTC(), nil
}

// VerifyMfaChallenge checks a challenge token's signature, expiry (no leeway), issuer, audience and
// purpose, and answers its claims; anything else is [ErrInvalidToken].
func (i *Issuer) VerifyMfaChallenge(token string) (MfaChallengeClaims, error) {
	parser := jwtv5.NewParser(
		jwtv5.WithValidMethods([]string{"HS256"}),
		jwtv5.WithTimeFunc(i.now),
		jwtv5.WithIssuer(IssuerClaim),
		jwtv5.WithExpirationRequired(),
	)
	var claims MfaChallengeClaims
	tok, err := parser.ParseWithClaims(token, &claims, i.keyFor)
	if err != nil {
		return MfaChallengeClaims{}, fmt.Errorf("%w: %w", ErrInvalidToken, err)
	}
	if len(claims.Audience) != 1 || claims.Audience[0] != MfaChallengeAudienceClaim || claims.Purpose != MfaChallengePurpose {
		return MfaChallengeClaims{}, fmt.Errorf("%w: not an MFA challenge", ErrInvalidToken)
	}
	if claims.Subject == "" || claims.ID == "" || claims.Bound == "" || len(claims.Offered) == 0 {
		return MfaChallengeClaims{}, fmt.Errorf("%w: MFA challenge without its person, id, binding or companies", ErrInvalidToken)
	}
	claims.kid, _ = tok.Header["kid"].(string)
	return claims, nil
}

// AmrPassword and AmrOTP are the RFC 8176 method values the access token's amr claim carries.
const (
	AmrPassword = "pwd"
	AmrOTP      = "otp"
)

// AmrOf is the amr claim of a session whose sign-in gave its second factor at mfaAt (zero: none).
func AmrOf(mfaAt time.Time) []string {
	if mfaAt.IsZero() {
		return []string{AmrPassword}
	}
	return []string{AmrPassword, AmrOTP}
}

// HasSecondFactor reports whether the token's sign-in gave a second factor (amr carries otp).
func (c *Claims) HasSecondFactor() bool {
	if c == nil {
		return false
	}
	for _, m := range c.Amr {
		if m == AmrOTP {
			return true
		}
	}
	return false
}

// StepUpTime is the token's step_up_at as a time (zero when it never stepped up).
func (c *Claims) StepUpTime() time.Time {
	if c == nil || c.StepUpAt == 0 {
		return time.Time{}
	}
	return time.Unix(c.StepUpAt, 0).UTC()
}

// unixOrZero is t in unix seconds, zero for the zero time.
func unixOrZero(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

// mfaChallengeDeviceMark is the challenge's mark of the known browser d in challenge jti, "" for none: a
// MAC under a key derived from the signing secret for this use alone, over the challenge's id and the
// digest, so no two challenges carry the same mark for one browser and the digest is not recoverable.
func mfaChallengeDeviceMark(secret []byte, jti string, d *login.DeviceDigest) string {
	if d == nil {
		return ""
	}
	mac := hmac.New(sha256.New, derivedKey(secret, "leadkart mfa challenge device v1"))
	_, _ = fmt.Fprintf(mac, "%s\x00", jti)
	mac.Write(d[:])
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// HasDevice reports whether the password step was counted on a known browser's rows.
func (c MfaChallengeClaims) HasDevice() bool { return c.Device != "" }

// MfaChallengeDevice reports whether challenge c, as [Issuer.VerifyMfaChallenge] answered it, was issued for
// the known browser d. Constant time.
func (i *Issuer) MfaChallengeDevice(c MfaChallengeClaims, d login.DeviceDigest) bool {
	secret, ok := i.secretOf(c.kid)
	return ok && c.HasDevice() && hmac.Equal([]byte(c.Device), []byte(mfaChallengeDeviceMark(secret, c.ID, &d)))
}
