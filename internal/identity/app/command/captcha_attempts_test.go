package command_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/app/command"
)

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
