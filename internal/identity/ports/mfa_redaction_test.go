package ports_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/identitytest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// Round 2 item 11: the MFA bodies carrying a secret, a recovery code or a code never print it, and
// their JSON is still the answer (no MarshalText: the owner reads the codes once).
func TestMfaBodies_RedactInEveryPrinterButNotOnTheWire(t *testing.T) {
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
		wire string
	}{
		{"ports.MfaSecretResponse", ports.MfaSecretResponse{Secret: secret, OTPAuthURI: uri}, secret},
		{"ports.MfaCodeRequest", ports.MfaCodeRequest{MfaToken: token, Code: code}, code},
		{"ports.MfaCodeOnlyRequest", ports.MfaCodeOnlyRequest{Code: code}, code},
		{"ports.MfaEnrolmentConfirmationResponse", ports.MfaEnrolmentConfirmationResponse{RecoveryCodes: []string{code}}, code},
		{"ports.RecoveryCodesResponse", ports.RecoveryCodesResponse{RecoveryCodes: []string{code}}, code},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			for _, p := range identitytest.WireRedactionProblems(c.v, c.name, leaks...) {
				t.Error(p)
			}
			body, err := json.Marshal(c.v)
			if err != nil || !strings.Contains(string(body), c.wire) {
				t.Fatalf("the JSON body lost what it answers: %s, %v", body, err)
			}
		})
	}
}
