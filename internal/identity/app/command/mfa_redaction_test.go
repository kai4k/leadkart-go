package command_test

import (
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
)

// Round 2 item 11: every command value holding an MFA secret, a recovery code or a code that may be
// one (and the challenge token beside it) redacts in String, GoString, Format and MarshalText.
func TestMfaCommandValues_RedactInEveryPrinter(t *testing.T) {
	t.Parallel()
	const (
		secret = "JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP"
		uri    = "otpauth://totp/LeadKart:a@b.test?secret=JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP"
		code   = "k7m2-p9q4-x3"
		token  = "challenge-token-abc123"
	)
	leaks := []string{secret, uri, code, token, "k7m2"}
	for _, c := range []struct {
		name string
		v    any
	}{
		{"command.MfaSecret", command.MfaSecret{Secret: secret, OTPAuthURI: uri}},
		{"command.MfaEnrolmentResult", command.MfaEnrolmentResult{RecoveryCodes: []string{code, code}}},
		{"command.RecoveryCodes", command.RecoveryCodes{code, code}},
		{"command.MfaEnrolmentConfirmCommand", command.MfaEnrolmentConfirmCommand{Token: token, Code: code}},
		{"command.MfaLoginCommand", command.MfaLoginCommand{Token: token, Code: code}},
		{"command.MeMfaEnrolmentConfirmCommand", command.MeMfaEnrolmentConfirmCommand{Code: code}},
		{"command.StepUpCommand", command.StepUpCommand{Code: code}},
		// round 3, M-B: the challenge and company-choice tokens (a challenge token is a 5-minute credential
		// that a valid code turns into a session)
		{"command.MfaChallenge", command.MfaChallenge{Token: token}},
		{"command.MfaRequiredError", &command.MfaRequiredError{Challenge: command.MfaChallenge{Token: token}}},
		{"command.CompanyChoice", command.CompanyChoice{Token: token}},
		{"command.CompanyChoiceRequiredError", &command.CompanyChoiceRequiredError{Choice: command.CompanyChoice{Token: token}}},
		{"command.ChooseCompanyCommand", command.ChooseCompanyCommand{Token: token}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			for _, p := range identitytest.RedactionProblems(c.v, c.name, leaks...) {
				t.Error(p)
			}
		})
	}
}
