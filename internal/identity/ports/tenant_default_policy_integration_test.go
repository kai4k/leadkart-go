//go:build integration

// arch-test:no-timeout-needed — every request carries t.Context(); no goroutines.
//
// arch-test:no-synctest — HTTP round trips and Postgres; no time-dependent logic.

// A company that never saved its security settings has the DEFAULT password
// policy, on every read that reports one, and a client that reads it can save it
// back. The OpenAPI PasswordPolicyDto declares min_length 8..128,
// max_failed_attempts 3..50 and lockout_minutes 0..1440; the web client's generated
// schema refuses anything else, so a zero here took a whole list down.

package ports_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// requireInContractPolicy asserts p satisfies every constraint of the spec's
// PasswordPolicyDto.
func requireInContractPolicy(t *testing.T, what string, p ports.PasswordPolicyDto) {
	t.Helper()
	if p.MinLength < 8 || p.MinLength > 128 || p.MaxFailedAttempts < 3 || p.MaxFailedAttempts > 50 ||
		p.LockoutMinutes < 0 || p.LockoutMinutes > 1440 {
		t.Errorf("%s: password_policy %+v is outside the OpenAPI PasswordPolicyDto bounds", what, p)
	}
}

func defaultPolicyDto() ports.PasswordPolicyDto {
	d := tenant.DefaultPasswordPolicy()
	return ports.PasswordPolicyDto{
		MinLength: d.MinLength(), RequireUppercase: d.RequireUppercase(), RequireLowercase: d.RequireLowercase(),
		RequireDigit: d.RequireDigit(), RequireSymbol: d.RequireSymbol(),
		MaxFailedAttempts: d.MaxFailedAttempts(), LockoutMinutes: d.LockoutMinutes(),
	}
}

func TestHTTP_FreshTenant_EveryReadReportsTheDefaultPasswordPolicy(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	fresh := f.RegisterAndLogin(t, "defpol")
	opTok := f.MintPlatformToken(t, "")
	want := defaultPolicyDto()

	for _, c := range []struct{ name, tok, path string }{
		{"detail", fresh.AccessToken, "/api/v1/tenants/" + fresh.TenantID},
		{"operator detail", opTok, "/api/v1/tenants/" + fresh.TenantID},
	} {
		dto := f.GetTenantDto(t, c.tok, c.path)
		requireInContractPolicy(t, c.name, dto.PasswordPolicy)
		if diff := cmp.Diff(want, dto.PasswordPolicy); diff != "" {
			t.Errorf("%s (-want +got):\n%s", c.name, diff)
		}
	}

	// Tenant list (?slug= filter) and the operator's list of every tenant.
	for _, path := range []string{"/api/v1/tenants?slug=" + fresh.Slug, "/api/v1/platform/tenants"} {
		r := f.AuthedJSON(t, http.MethodGet, path, opTok, nil)
		if r.Status != http.StatusOK {
			t.Fatalf("GET %s: %d %s", path, r.Status, r.Body)
		}
		var lr ports.ListTenantsResponse
		if err := json.Unmarshal(r.Body, &lr); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
		found := false
		for _, tn := range lr.Tenants {
			requireInContractPolicy(t, path+" "+tn.Slug, tn.PasswordPolicy)
			if tn.ID == fresh.TenantID {
				found = true
				if diff := cmp.Diff(want, tn.PasswordPolicy); diff != "" {
					t.Errorf("%s (-want +got):\n%s", path, diff)
				}
			}
		}
		if !found {
			t.Errorf("%s: the fresh tenant is not listed: %s", path, r.Body)
		}
	}

	// Capabilities: the rules a member sees.
	r := f.AuthedJSON(t, http.MethodGet, "/api/v1/auth/me/capabilities", fresh.AccessToken, nil)
	if r.Status != http.StatusOK {
		t.Fatalf("capabilities: %d %s", r.Status, r.Body)
	}
	var caps ports.CapabilitiesDto
	if err := json.Unmarshal(r.Body, &caps); err != nil {
		t.Fatalf("decode capabilities: %v", err)
	}
	if p := caps.PasswordPolicy; p.MinLength != want.MinLength || !p.RequiresUppercase || !p.RequiresLowercase || !p.RequiresDigit || !p.RequiresSymbol {
		t.Errorf("capabilities password_policy = %+v, want the default", p)
	}
}

// What a client that read the projected default sends back is accepted, persists,
// and reads back identical.
func TestHTTP_FreshTenant_SecuritySettingsSaveRoundTrips(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	fresh := f.RegisterAndLogin(t, "defrt")
	path := "/api/v1/tenants/" + fresh.TenantID

	before := f.GetTenantDto(t, fresh.AccessToken, path)
	r := f.AuthedJSON(t, http.MethodPatch, path+"/settings", fresh.AccessToken,
		ports.UpdateTenantSettingsRequest{PasswordPolicy: before.PasswordPolicy})
	if r.Status != http.StatusOK {
		t.Fatalf("saving the read-back default: %d %s", r.Status, r.Body)
	}
	after := f.GetTenantDto(t, fresh.AccessToken, path)
	// Saving the default makes it explicit (a real change), so the version moves by one (C5-1);
	// every other field reads back identical.
	if after.Version != before.Version+1 {
		t.Errorf("version after the save = %d, want %d", after.Version, before.Version+1)
	}
	if diff := cmp.Diff(before, after, cmpopts.IgnoreFields(ports.TenantDto{}, "Version")); diff != "" {
		t.Errorf("tenant after saving its own default (-before +after):\n%s", diff)
	}
	requireInContractPolicy(t, "after save", after.PasswordPolicy)
}

// The same class of defect, for the other fresh-resource shapes: every array the
// spec marks required must be an array ([]), never null, on a company that has
// just been created and has nothing in it yet; and the capabilities' rank / tier
// stay inside their declared range / enum.
func TestHTTP_FreshTenant_RequiredArraysAreNeverNull(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	fresh := f.RegisterAndLogin(t, "defarr")
	opTok := f.MintPlatformToken(t, "")
	for _, c := range []struct{ path, tok, key string }{
		{"/api/v1/auth/me/capabilities", fresh.AccessToken, "permissions"},
		{"/api/v1/auth/me/capabilities", fresh.AccessToken, "effective_permissions"},
		{"/api/v1/auth/me/capabilities", fresh.AccessToken, "roles"},
		{"/api/v1/roles", fresh.AccessToken, "roles"},
		{"/api/v1/users", fresh.AccessToken, "users"},
		{"/api/v1/auth/sessions", fresh.AccessToken, "sessions"},
		{"/api/v1/permission-requests", fresh.AccessToken, "requests"},
		{"/api/v1/tenants?slug=no-such-" + fresh.Slug, opTok, "tenants"},
		{"/api/v1/platform/impersonation/sessions", opTok, "sessions"},
	} {
		r := f.AuthedJSON(t, http.MethodGet, c.path, c.tok, nil)
		if r.Status != http.StatusOK {
			t.Errorf("GET %s: %d %s", c.path, r.Status, r.Body)
			continue
		}
		var m map[string]json.RawMessage
		if err := json.Unmarshal(r.Body, &m); err != nil {
			t.Errorf("decode %s: %v", c.path, err)
			continue
		}
		if raw := string(m[c.key]); raw == "" || raw == "null" {
			t.Errorf("GET %s: required array %q is %q, want []", c.path, c.key, raw)
		}
	}

	r := f.AuthedJSON(t, http.MethodGet, "/api/v1/auth/me/capabilities", fresh.AccessToken, nil)
	var caps ports.CapabilitiesDto
	if err := json.Unmarshal(r.Body, &caps); err != nil {
		t.Fatalf("decode capabilities: %v", err)
	}
	if caps.Rank < 0 || caps.Rank > 99 || caps.Tier == "" {
		t.Errorf("capabilities rank/tier = %d/%q is outside the declared range", caps.Rank, caps.Tier)
	}
}
