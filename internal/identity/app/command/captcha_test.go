package command_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	altcha "github.com/altcha-org/altcha-lib-go/v2"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"strings"
	"testing"
	"time"
)

const captchaTestKey = "captcha-unit-key-0123456789-abcdefgh"

// farFuture is the tests' clock: the library judges expiry by the wall clock, so a challenge
// issued "now" must lie ahead of it.
func farFuture() time.Time { return time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC) }

// spentSignatures is the used-challenge store of these tests.
type spentSignatures map[string]time.Duration

func (s spentSignatures) Claim(_ context.Context, signature string, ttl time.Duration) bool {
	if _, used := s[signature]; used {
		return false
	}
	s[signature] = ttl
	return true
}

func cheapCaptcha(key string, used command.CaptchaClaimer, now func() time.Time) *command.SignInCaptcha {
	return command.NewSignInCaptcha(key, used, now).WithWork(1, 5, 20)
}

// solveCaptcha does what the web widget does: finds the counter and posts
// base64(JSON {challenge, solution}).
func solveCaptcha(t *testing.T, ch altcha.Challenge) altcha.Payload {
	t.Helper()
	sol, err := altcha.SolveChallenge(altcha.SolveChallengeOptions{Challenge: ch, DeriveKey: altcha.DeriveKeyPBKDF2()})
	if err != nil || sol == nil {
		t.Fatalf("SolveChallenge: %v (solution %v)", err, sol)
	}
	return altcha.Payload{Challenge: ch, Solution: *sol}
}

func encodeCaptcha(t *testing.T, p altcha.Payload) string {
	t.Helper()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return base64.StdEncoding.EncodeToString(raw)
}

func issuedPayload(t *testing.T, c *command.SignInCaptcha) altcha.Payload {
	t.Helper()
	ch, err := c.Challenge()
	if err != nil {
		t.Fatalf("Challenge: %v", err)
	}
	return solveCaptcha(t, ch)
}

func TestSignInCaptcha_ASolvedChallengeWorksOnce(t *testing.T) {
	t.Parallel()
	used := spentSignatures{}
	c := cheapCaptcha(captchaTestKey, used, farFuture)
	p := issuedPayload(t, c)

	if err := c.Verify(t.Context(), encodeCaptcha(t, p)); err != nil {
		t.Fatalf("first use: %v", err)
	}
	if err := c.Verify(t.Context(), encodeCaptcha(t, p)); !errors.Is(err, command.ErrCaptchaInvalid) {
		t.Fatalf("replay = %v, want ErrCaptchaInvalid", err)
	}
	ttl := used[p.Challenge.Signature]
	if ttl <= 0 || ttl > command.CaptchaTTL+time.Minute {
		t.Fatalf("spent entry kept %v, want about the challenge's remaining life", ttl)
	}
}

func TestSignInCaptcha_TheChallengeExpiresShortly(t *testing.T) {
	t.Parallel()
	now := farFuture()
	ch, err := cheapCaptcha(captchaTestKey, spentSignatures{}, func() time.Time { return now }).Challenge()
	if err != nil {
		t.Fatalf("Challenge: %v", err)
	}
	if got, want := ch.Parameters.ExpiresAt, now.Add(command.CaptchaTTL).Unix(); got != want {
		t.Fatalf("expiresAt = %d, want %d", got, want)
	}
}

func TestSignInCaptcha_Refusals(t *testing.T) {
	t.Parallel()
	past := func() time.Time { return time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC) }
	cases := map[string]struct {
		solution func(t *testing.T, c *command.SignInCaptcha) string
		want     error
		spends   bool // the challenge is ours, so the attempt uses it up
	}{
		"missing": {
			func(*testing.T, *command.SignInCaptcha) string { return "" },
			command.ErrCaptchaRequired, false,
		},
		"not base64": {
			func(*testing.T, *command.SignInCaptcha) string { return "%%%" },
			command.ErrCaptchaInvalid, false,
		},
		"not json": {
			func(*testing.T, *command.SignInCaptcha) string {
				return base64.StdEncoding.EncodeToString([]byte("nope"))
			},
			command.ErrCaptchaInvalid, false,
		},
		"too long": {
			func(*testing.T, *command.SignInCaptcha) string { return strings.Repeat("A", 5000) },
			command.ErrCaptchaInvalid, false,
		},
		"signed with another key": {
			func(t *testing.T, _ *command.SignInCaptcha) string {
				other := cheapCaptcha("another-key-0123456789-abcdefghijklm", spentSignatures{}, farFuture)
				return encodeCaptcha(t, issuedPayload(t, other))
			},
			command.ErrCaptchaInvalid, false,
		},
		"expired": {
			func(t *testing.T, _ *command.SignInCaptcha) string {
				old := cheapCaptcha(captchaTestKey, spentSignatures{}, past)
				return encodeCaptcha(t, issuedPayload(t, old))
			},
			command.ErrCaptchaInvalid, false,
		},
		"wrong derived key": {
			func(t *testing.T, c *command.SignInCaptcha) string {
				p := issuedPayload(t, c)
				p.Solution.DerivedKey = strings.Repeat("0", 64)
				return encodeCaptcha(t, p)
			},
			command.ErrCaptchaInvalid, true,
		},
		"tampered expiry": {
			func(t *testing.T, c *command.SignInCaptcha) string {
				p := issuedPayload(t, c)
				p.Challenge.Parameters.ExpiresAt += 3600
				return encodeCaptcha(t, p)
			},
			command.ErrCaptchaInvalid, false,
		},
		"cheaper challenge under the old signature": {
			func(t *testing.T, c *command.SignInCaptcha) string {
				p := issuedPayload(t, c)
				p.Challenge.Parameters.KeyPrefix = "0" // any counter in sixteen solves it
				p.Solution = solveCaptcha(t, p.Challenge).Solution
				return encodeCaptcha(t, p)
			},
			command.ErrCaptchaInvalid, false,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			used := spentSignatures{}
			c := cheapCaptcha(captchaTestKey, used, farFuture)
			if err := c.Verify(t.Context(), tc.solution(t, c)); !errors.Is(err, tc.want) {
				t.Fatalf("Verify = %v, want %v", err, tc.want)
			}
			if got := len(used) == 1; got != tc.spends {
				t.Fatalf("spent = %v, want %v", used, tc.spends)
			}
		})
	}
}

// The captcha stands before every account lookup and password check: the router
// below panics when asked anything.
func TestLogin_CaptchaIsCheckedBeforeTheAccountIsLookedUp(t *testing.T) {
	t.Parallel()
	addr, err := email.New("someone@example.com")
	if err != nil {
		t.Fatal(err)
	}
	h := loginHandlerForFailurePaths(t, untouchableRouter{}, nil).
		WithCaptcha(cheapCaptcha(captchaTestKey, spentSignatures{}, farFuture))

	for solution, want := range map[string]error{"": command.ErrCaptchaRequired, "%%%": command.ErrCaptchaInvalid} {
		_, err := h.Handle(t.Context(), command.LoginCommand{Email: addr, Password: "x", Captcha: solution})
		if !errors.Is(err, want) {
			t.Fatalf("Handle(captcha %q) = %v, want %v", solution, err, want)
		}
	}
}

type untouchableRouter struct{ command.AuthRouter }

// Verifying compares the posted key with the challenge's signed key signature and derives
// nothing: a solution with the right key and another counter passes.
func TestSignInCaptcha_VerifyingDerivesNothing(t *testing.T) {
	t.Parallel()
	c := cheapCaptcha(captchaTestKey, spentSignatures{}, farFuture)
	p := issuedPayload(t, c)
	if p.Challenge.Parameters.KeySignature == "" {
		t.Fatal("the challenge carries no key signature")
	}
	p.Solution.Counter++
	if err := c.Verify(t.Context(), encodeCaptcha(t, p)); err != nil {
		t.Fatalf("Verify = %v: the server derived the key again", err)
	}
}

func TestSignInCaptcha_AWrongSolutionSpendsTheChallenge(t *testing.T) {
	t.Parallel()
	used := spentSignatures{}
	c := cheapCaptcha(captchaTestKey, used, farFuture)
	p := issuedPayload(t, c)
	wrong := p
	wrong.Solution.DerivedKey = strings.Repeat("0", len(p.Solution.DerivedKey))

	if err := c.Verify(t.Context(), encodeCaptcha(t, wrong)); !errors.Is(err, command.ErrCaptchaInvalid) {
		t.Fatalf("wrong solution = %v, want ErrCaptchaInvalid", err)
	}
	if _, spent := used[p.Challenge.Signature]; !spent {
		t.Fatal("a wrong solution left the challenge unspent")
	}
	if err := c.Verify(t.Context(), encodeCaptcha(t, p)); !errors.Is(err, command.ErrCaptchaInvalid) {
		t.Fatalf("right solution after a wrong one = %v, want ErrCaptchaInvalid", err)
	}
}
