package ports

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/app/command"
)

// A wrong code is 401 while signing in (no session exists) and 403 with no WWW-Authenticate once
// signed in, so the BFF never takes it for a dead token; both carry attempts_left.
func TestMfaRefusals_OnTheWire(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		write     func(http.ResponseWriter, error) bool
		err       error
		status    int
		body      []string
		challenge bool
	}{
		{"sign-in asks for a code", writeMfaRequired, &command.MfaRequiredError{}, 403, []string{`"mfa_required"`, `"mfa_token"`}, false},
		{"sign-in asks to enrol", writeMfaRequired, &command.MfaRequiredError{Enrol: true}, 403, []string{`"mfa_enrolment_required"`}, false},
		{"sign-in wrong code", writeMfaStepRefusal, &command.MfaCodeInvalidError{AttemptsLeft: 8}, 401, []string{`"mfa_code_invalid"`, `"attempts_left":8`}, false},
		{"sign-in expired challenge", writeMfaStepRefusal, command.ErrMfaChallengeExpired, 401, []string{`"mfa_challenge_expired"`}, false},
		{"signed-in wrong code", writeSignedInMfaRefusal, &command.MfaCodeInvalidError{AttemptsLeft: 9}, 403, []string{`"mfa_code_invalid"`, `"attempts_left":9`}, false},
		{"signed-in no factor", writeSignedInMfaRefusal, command.ErrMfaNotOffered, 403, []string{`"mfa_not_offered"`}, false},
		{"signed-in old step-up", writeSignedInMfaRefusal, command.ErrStepUpRequired, 403, []string{`"step_up_required"`}, false},
		{"signed-in replaced session", writeSignedInMfaRefusal, command.ErrSessionNotCurrent, 401, []string{`"stale_token"`}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			if !tc.write(rec, tc.err) {
				t.Fatal("not answered")
			}
			if rec.Code != tc.status {
				t.Fatalf("status %d, want %d", rec.Code, tc.status)
			}
			for _, want := range tc.body {
				if !strings.Contains(rec.Body.String(), want) {
					t.Fatalf("body %s, want %s", rec.Body.String(), want)
				}
			}
			if got := rec.Header().Get("WWW-Authenticate") != ""; got != tc.challenge {
				t.Fatalf("WWW-Authenticate present = %v, want %v", got, tc.challenge)
			}
		})
	}
}
