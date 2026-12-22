//go:build integration

// arch-test:no-timeout-needed — newE2EFixture → startWiredPostgresForHTTP uses
// context.WithTimeout(90s) internally; per-request HTTP uses t.Context().

// GET /api/v1/tenants?slug= enumeration-safety matrix (the one slug lookup;
// the /tenants/by-slug/{slug} path shape is removed, ADR 0049, 0052).
//
// Slugs are human-readable + guessable (the company name); the canonical
// security property is that callers who lack access see an empty list,
// indistinguishable from "slug does not exist" (ADR 0044).
//
//   | Caller              | Slug exists, theirs | Others slug | Missing slug | Bad slug |
//   |---------------------|---------------------|-------------|--------------|----------|
//   | Tenant admin (A)    | 200, 1 tenant       | 200, empty  | 200, empty   | 400      |
//   | Platform operator   | 200, 1 tenant       | 200, 1      | 200, empty   | 400      |
//   | Unauthenticated     | 401                 |             |              |          |

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func (f e2eFixture) tenantsBySlug(t *testing.T, tok, slug string) (httpResp, []ports.TenantDto) {
	t.Helper()
	r := f.authedJSON(t, http.MethodGet, "/api/v1/tenants?slug="+slug, tok, nil)
	var lr ports.ListTenantsResponse
	if r.status == http.StatusOK {
		if err := json.Unmarshal(r.body, &lr); err != nil {
			t.Fatalf("decode list by slug: %v (%s)", err, r.body)
		}
	}
	return r, lr.Tenants
}

func TestE2E_TenantBySlug_OwnSlugReturnsTheTenant(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	tenantA := f.registerAndLogin(t, "acme")

	r, got := f.tenantsBySlug(t, tenantA.AccessToken, tenantA.Slug)
	if r.status != http.StatusOK || len(got) != 1 {
		t.Fatalf("own slug: %d with %d tenants, want 200 with 1; body=%s", r.status, len(got), r.body)
	}
	if got[0].ID != tenantA.TenantID || got[0].Slug != tenantA.Slug {
		t.Errorf("tenant = %q/%q, want %q/%q", got[0].ID, got[0].Slug, tenantA.TenantID, tenantA.Slug)
	}
}

// The load-bearing security property: another company's slug and a missing slug answer the same
// bytes (200, empty list), so response-shape diffing cannot tell "real but private" from "none".
func TestE2E_TenantBySlug_OthersAndMissingSlugAreIndistinguishable(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	tenantA := f.registerAndLogin(t, "acme")
	tenantB := f.registerAndLogin(t, "globex")

	cross, tenants := f.tenantsBySlug(t, tenantA.AccessToken, tenantB.Slug)
	if cross.status != http.StatusOK || len(tenants) != 0 {
		t.Fatalf("other tenant's slug: %d with %d tenants, want 200 with 0; body=%s", cross.status, len(tenants), cross.body)
	}
	missing, _ := f.tenantsBySlug(t, tenantA.AccessToken, "nonexistent-"+ids.NewV7().String()[:8])
	if cross.status != missing.status || !bytes.Equal(cross.body, missing.body) {
		t.Errorf("enumeration leak: cross-tenant=%d %s, missing=%d %s", cross.status, cross.body, missing.status, missing.body)
	}
}

func TestE2E_TenantBySlug_InvalidSlugReturns400(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	tenantA := f.registerAndLogin(t, "acme")

	resp := f.authedJSON(t, http.MethodGet, "/api/v1/tenants?slug=has%20space", tenantA.AccessToken, nil)
	if resp.status != http.StatusBadRequest {
		t.Fatalf("invalid slug: status %d, want 400; body=%s", resp.status, resp.body)
	}
	if er := decodeError(t, resp.body); er.Error != ports.ErrCodeInvalidSlug {
		t.Errorf("error code: got %q, want %q", er.Error, ports.ErrCodeInvalidSlug)
	}
}

func TestE2E_TenantBySlug_PlatformOperatorSeesAnySlug(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	tenantA := f.registerAndLogin(t, "acme")
	tenantB := f.registerAndLogin(t, "globex")
	platformTok := f.mintPlatformToken(t, "")

	for _, want := range []registeredTenant{tenantA, tenantB} {
		r, got := f.tenantsBySlug(t, platformTok, want.Slug)
		if r.status != http.StatusOK || len(got) != 1 || got[0].ID != want.TenantID {
			t.Errorf("operator reads %s: %d %s, want 200 with the tenant", want.Slug, r.status, r.body)
		}
	}
	r, got := f.tenantsBySlug(t, platformTok, "nonexistent-"+ids.NewV7().String()[:8])
	if r.status != http.StatusOK || len(got) != 0 {
		t.Errorf("operator, missing slug: %d %s, want 200 with an empty list", r.status, r.body)
	}
}

func TestE2E_TenantBySlug_UnauthenticatedReturns401(t *testing.T) {
	t.Parallel()
	f := newE2EFixture(t)
	tenantA := f.registerAndLogin(t, "acme")

	// arch-test:http-justified — http.DefaultClient.Do hits f.URL which IS the httptest.NewServer.URL set up in newE2EFixture; the real mux + full middleware chain is exercised, just via the fixture's wrapper.
	req, _ := http.NewRequest(http.MethodGet, f.URL+"/api/v1/tenants?slug="+tenantA.Slug, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("GET no-token: status %d, want 401", resp.StatusCode)
	}
}
