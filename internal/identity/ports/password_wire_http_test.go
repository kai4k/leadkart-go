package ports

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// The wire contract of a refused password at every password set.
func TestPasswordRefusals_StatusCodeAndField(t *testing.T) {
	t.Parallel()
	rules := []string{"min_length", "requires_symbol"}
	for _, tc := range []struct {
		err   error
		code  string
		rules []string
	}{
		{fmt.Errorf("command: %w", command.ErrPasswordBreached), "password_breached", nil},
		{fmt.Errorf("command: %w", &tenant.PasswordPolicyViolation{Rules: rules}), "password_policy_violation", rules},
	} {
		rec := httptest.NewRecorder()
		written := writePasswordPolicyError(rec, "new_password", tc.err)
		var er ErrorResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &er); !written || err != nil {
			t.Fatalf("%s: written=%v %v %s", tc.code, written, err, rec.Body)
		}
		if rec.Code != http.StatusUnprocessableEntity || er.Error != tc.code || !slices.Equal(er.Errors["new_password"], tc.rules) {
			t.Errorf("%s: %d %s, want 422 with rules %v on new_password", tc.code, rec.Code, rec.Body, tc.rules)
		}
	}
}
