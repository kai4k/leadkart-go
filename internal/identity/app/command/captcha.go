package command

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"time"

	altcha "github.com/altcha-org/altcha-lib-go/v2"
)

// The sign-in captcha is an ALTCHA proof of work (ADR 0093): the server signs a
// challenge, the browser finds the number that solves it, and the sign-in carries
// both back. It filters bots; it says nothing about accounts.

// CaptchaTTL is how long an issued challenge may be solved and used.
const CaptchaTTL = 5 * time.Minute

const (
	// The work: the solver runs PBKDF2 at captchaCost once per number it tries,
	// and the number is drawn from [captchaMinCounter, captchaMinCounter+captchaCounterSpan).
	captchaAlgorithm   = "PBKDF2/SHA-256"
	captchaCost        = 5000
	captchaKeyLength   = 32
	captchaMinCounter  = 1000
	captchaCounterSpan = 2000

	// captchaMaxLength bounds a posted solution; a real one is under 1 KB.
	captchaMaxLength = 4096
)

var (
	// ErrCaptchaRequired is a sign-in without a solved captcha.
	ErrCaptchaRequired = errors.New("command: captcha required")
	// ErrCaptchaInvalid is a captcha that is not ours, expired, wrong or already used.
	ErrCaptchaInvalid = errors.New("command: captcha invalid")
)

// CaptchaClaimer spends attempted challenges: Claim reports whether signature was
// unused, and keeps it spent for ttl.
type CaptchaClaimer interface {
	Claim(ctx context.Context, signature string, ttl time.Duration) bool
}

// SignInCaptcha issues and verifies sign-in challenges.
type SignInCaptcha struct {
	key         string
	keySigKey   string // signs each challenge's solved key, so verifying derives nothing
	used        CaptchaClaimer
	now         func() time.Time
	cost        int
	minCounter  int
	counterSpan int
}

// NewSignInCaptcha wires the captcha over its HMAC key.
func NewSignInCaptcha(key string, used CaptchaClaimer, now func() time.Time) *SignInCaptcha {
	if key == "" {
		panic("command: NewSignInCaptcha key required")
	}
	if used == nil {
		panic("command: NewSignInCaptcha used-captcha store required")
	}
	if now == nil {
		panic("command: NewSignInCaptcha now required")
	}
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte("altcha-key-sig"))
	return &SignInCaptcha{
		key: key, keySigKey: hex.EncodeToString(mac.Sum(nil)), used: used, now: now,
		cost: captchaCost, minCounter: captchaMinCounter, counterSpan: captchaCounterSpan,
	}
}

// WithWork replaces the amount of work a challenge asks for (tests solve cheap ones).
func (c *SignInCaptcha) WithWork(cost, minCounter, counterSpan int) *SignInCaptcha {
	out := *c
	out.cost, out.minCounter, out.counterSpan = cost, minCounter, counterSpan
	return &out
}

// Challenge issues a signed challenge. Nothing is stored until it is used.
func (c *SignInCaptcha) Challenge() (altcha.Challenge, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(int64(c.counterSpan)))
	if err != nil {
		return altcha.Challenge{}, fmt.Errorf("command: captcha number: %w", err)
	}
	counter := c.minCounter + int(n.Int64())
	expires := c.now().Add(CaptchaTTL)
	ch, err := altcha.CreateChallenge(altcha.CreateChallengeOptions{
		Algorithm:              captchaAlgorithm,
		Cost:                   c.cost,
		KeyLength:              captchaKeyLength,
		Counter:                &counter,
		DeriveKey:              altcha.DeriveKeyPBKDF2(),
		ExpiresAt:              &expires,
		HMACSignatureSecret:    c.key,
		HMACKeySignatureSecret: c.keySigKey,
	})
	if err != nil {
		return altcha.Challenge{}, fmt.Errorf("command: captcha challenge: %w", err)
	}
	return ch, nil
}

// Verify accepts the widget's payload, base64(JSON {challenge, solution}). A challenge
// we signed gets ONE attempt, right or wrong. No key is derived: the posted key is
// checked against the signed key signature, so an attempt costs two HMACs.
func (c *SignInCaptcha) Verify(ctx context.Context, payload string) error {
	if payload == "" {
		return ErrCaptchaRequired
	}
	if len(payload) > captchaMaxLength {
		return ErrCaptchaInvalid
	}
	raw, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		return ErrCaptchaInvalid
	}
	var p altcha.Payload
	if err := json.Unmarshal(raw, &p); err != nil {
		return ErrCaptchaInvalid
	}
	// No DeriveKey: a challenge without a key signature is refused, never derived.
	res, err := altcha.VerifySolution(altcha.VerifySolutionOptions{
		Challenge:              p.Challenge,
		Solution:               p.Solution,
		HMACSignatureSecret:    c.key,
		HMACKeySignatureSecret: c.keySigKey,
	})
	// A forged or expired challenge stops here and is not recorded.
	if res.InvalidSignature == nil || *res.InvalidSignature {
		return ErrCaptchaInvalid
	}
	// One second past the signed expiry (whole seconds), after which the library refuses it anyway.
	left := time.Unix(p.Challenge.Parameters.ExpiresAt+1, 0).Sub(c.now())
	if left <= 0 || !c.used.Claim(ctx, p.Challenge.Signature, left) {
		return ErrCaptchaInvalid
	}
	if err != nil || !res.Verified {
		return ErrCaptchaInvalid
	}
	return nil
}

// WithCaptcha returns the handler requiring a solved captcha on every sign-in.
func (h LoginHandler) WithCaptcha(c *SignInCaptcha) LoginHandler {
	h.captcha = c
	return h
}

func (h LoginHandler) checkCaptcha(ctx context.Context, payload string) error {
	if h.captcha == nil {
		return nil
	}
	return h.captcha.Verify(ctx, payload)
}
