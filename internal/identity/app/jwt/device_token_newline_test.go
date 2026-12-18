package jwt_test

import (
	"strings"
	"testing"
)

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
