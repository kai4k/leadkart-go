//go:build integration

package hosttest

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

const (
	StrongPw     = "Correct-Horse-Battery-9!"
	WeakPw       = "weak"
	LenientPw    = "tulipfog" // lowercase only, 8 characters, and not a sequence the breach list refuses (abcdefgh is)
	policyDetail = "password does not satisfy the tenant password policy"
)

func (f HTTPFixture) RequirePolicyViolation(t *testing.T, r HttpResp, field string, want []string) {
	t.Helper()
	if r.Status != http.StatusUnprocessableEntity {
		t.Fatalf("want 422, got %d %s", r.Status, r.Body)
	}
	er := DecodeError(t, r.Body)
	if er.Error != "password_policy_violation" || !slices.Equal(er.Errors[field], want) || len(er.Errors) != 1 {
		t.Fatalf("body: %s (want %s: %v)", r.Body, field, want)
	}
	if strings.Contains(string(r.Body), WeakPw+"\"") || strings.Contains(string(r.Body), StrongPw) || er.Detail != policyDetail {
		t.Fatalf("the answer must carry rule codes and a fixed detail, never the password: %s", r.Body)
	}
}

func (f HTTPFixture) SetPolicy(t *testing.T, tn RegisteredTenant, minLen int, classes bool) {
	t.Helper()
	r := f.AuthedJSON(t, http.MethodPatch, "/api/v1/tenants/"+tn.TenantID+"/settings", tn.AccessToken,
		ports.UpdateTenantSettingsRequest{PasswordPolicy: ports.PasswordPolicyDto{
			MinLength: minLen, RequireUppercase: classes, RequireLowercase: classes, RequireDigit: classes, RequireSymbol: classes,
			MaxFailedAttempts: 5, LockoutMinutes: 15,
		}})
	if r.Status != http.StatusOK {
		t.Fatalf("set policy: %d %s", r.Status, r.Body)
	}
}

func (f HTTPFixture) CapabilitiesPolicy(t *testing.T, token string, headers map[string]string) ports.PasswordRulesDto {
	t.Helper()
	r := f.DoWithHeaders(t, http.MethodGet, "/api/v1/auth/me/capabilities", token, nil, headers)
	if r.Status != http.StatusOK {
		t.Fatalf("capabilities: %d %s", r.Status, r.Body)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(r.Body, &raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["password_policy"]; !ok {
		t.Fatalf("capabilities has no password_policy (it is required): %s", r.Body)
	}
	var cd ports.CapabilitiesDto
	if err := json.Unmarshal(r.Body, &cd); err != nil {
		t.Fatal(err)
	}
	return cd.PasswordPolicy
}
