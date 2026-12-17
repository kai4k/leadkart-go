package jwt

import (
	"errors"
	"fmt"
	"time"

	jwtv5 "github.com/golang-jwt/jwt/v5"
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

// MfaChallengeClaims is what a challenge binds: the person (sub), the fingerprint of the offered
// logins' stamps read under the lock that verified the password (Stamp), the number of sessions the
// person ever opened then (Opened: a session opened since, this challenge's own included, kills it),
// the memberships the password proved whose companies' members may sign in (Offered), whether the
// person enrols a factor (Enrol) and the sign-in's device label. It never carries a company choice:
// the factor is asked first (spec "Two-step sign-in: order and modes").
type MfaChallengeClaims struct {
	jwtv5.RegisteredClaims

	Purpose     string   `json:"purpose"`
	Stamp       string   `json:"stamp"`
	Opened      int      `json:"opened"`
	Offered     []string `json:"offered"`
	Enrol       bool     `json:"enrol,omitzero"`
	DeviceLabel string   `json:"device_label,omitzero"`
}

// Current reports whether the challenge is still bound to stamp and opened.
func (c MfaChallengeClaims) Current(stamp string, opened int) bool {
	return c.Stamp == stamp && c.Opened == opened
}

// MfaChallengeArgs is what [Issuer.IssueMfaChallenge] binds; see [MfaChallengeClaims].
type MfaChallengeArgs struct {
	PersonID      string
	SecurityStamp string
	Opened        int
	Offered       []string
	Enrol         bool
	DeviceLabel   string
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
		Purpose: MfaChallengePurpose, Stamp: a.SecurityStamp, Opened: a.Opened, Offered: a.Offered,
		Enrol: a.Enrol, DeviceLabel: a.DeviceLabel,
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
	if _, err := parser.ParseWithClaims(token, &claims, i.keyFor); err != nil {
		return MfaChallengeClaims{}, fmt.Errorf("%w: %w", ErrInvalidToken, err)
	}
	if len(claims.Audience) != 1 || claims.Audience[0] != MfaChallengeAudienceClaim || claims.Purpose != MfaChallengePurpose {
		return MfaChallengeClaims{}, fmt.Errorf("%w: not an MFA challenge", ErrInvalidToken)
	}
	if claims.Subject == "" || claims.ID == "" || claims.Stamp == "" || len(claims.Offered) == 0 {
		return MfaChallengeClaims{}, fmt.Errorf("%w: MFA challenge without its person, id, stamp or companies", ErrInvalidToken)
	}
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
