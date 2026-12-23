//go:build integration

// arch-test:no-timeout-needed — newHTTPFixture bounds container startup; per-request
// HTTP uses t.Context() (auto-canceled on test end).

// GET /api/v1/search is gated per category: the route needs ANY of
// platform.tenants.view / platform.users.view, each category needs its own
// permission, and an explicitly requested category the caller may not see is a
// 403 naming it.

package ports_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/slug"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/host/hosttest"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

func TestHTTP_Search_GatedPerCategory(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	p := permission.IdentityPermissions
	f.RegisterAndLogin(t, "srchcat")

	tenantsOnly := hosttest.MintOperatorJWTExact(t, f, "", []string{p.Platform.TenantsView}, false)
	usersOnly := hosttest.MintOperatorJWTExact(t, f, "", []string{p.Platform.UsersView}, false)
	both := hosttest.MintOperatorJWTExact(t, f, "", []string{p.Platform.TenantsView, p.Platform.UsersView}, false)
	none := hosttest.MintOperatorJWTExact(t, f, "", nil, false)

	cases := []struct {
		name        string
		token       string
		include     string
		wantStatus  int
		wantTenants bool
		wantPersons bool
		wantNamed   string // category the 403 must name
	}{
		{"tenants-only, default", tenantsOnly, "", http.StatusOK, true, false, ""},
		{"tenants-only, include=tenants", tenantsOnly, "&include=tenants", http.StatusOK, true, false, ""},
		{"tenants-only, include=persons", tenantsOnly, "&include=persons", http.StatusForbidden, false, false, "persons"},
		{"tenants-only, include=persons,tenants", tenantsOnly, "&include=persons,tenants", http.StatusForbidden, false, false, "persons"},
		{"users-only, default", usersOnly, "", http.StatusOK, false, true, ""},
		{"users-only, include=persons", usersOnly, "&include=persons", http.StatusOK, false, true, ""},
		{"users-only, include=tenants", usersOnly, "&include=tenants", http.StatusForbidden, false, false, "tenants"},
		{"both, default", both, "", http.StatusOK, true, true, ""},
		{"both, include=persons,tenants", both, "&include=persons,tenants", http.StatusOK, true, true, ""},
		{"neither", none, "", http.StatusForbidden, false, false, ""},
	}
	for _, tc := range cases {
		r := f.AuthedJSON(t, http.MethodGet, "/api/v1/search?q=srchcat"+tc.include, tc.token, nil)
		if r.Status != tc.wantStatus {
			t.Errorf("%s: %d %s, want %d", tc.name, r.Status, r.Body, tc.wantStatus)
			continue
		}
		if tc.wantNamed != "" && !strings.Contains(string(r.Body), tc.wantNamed) {
			t.Errorf("%s: 403 body must name %q: %s", tc.name, tc.wantNamed, r.Body)
		}
		if r.Status != http.StatusOK {
			continue
		}
		var sr ports.SearchResponse
		if err := json.Unmarshal(r.Body, &sr); err != nil {
			t.Fatalf("%s: decode: %v", tc.name, err)
		}
		if (len(sr.Tenants) > 0) != tc.wantTenants || (len(sr.Persons) > 0) != tc.wantPersons {
			t.Errorf("%s: tenants=%d persons=%d, want tenants=%v persons=%v", tc.name, len(sr.Tenants), len(sr.Persons), tc.wantTenants, tc.wantPersons)
		}
	}
}

// A cached answer for one authorised category set is never served to a caller
// with a different one.
func TestHTTP_Search_CacheDoesNotCrossCategories(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	p := permission.IdentityPermissions
	f.RegisterAndLogin(t, "srchcache")
	both := hosttest.MintOperatorJWTExact(t, f, "", []string{p.Platform.TenantsView, p.Platform.UsersView}, false)
	tenantsOnly := hosttest.MintOperatorJWTExact(t, f, "", []string{p.Platform.TenantsView}, false)

	if r := f.AuthedJSON(t, http.MethodGet, "/api/v1/search?q=srchcache", both, nil); r.Status != http.StatusOK {
		t.Fatalf("warm cache: %d %s", r.Status, r.Body)
	}
	r := f.AuthedJSON(t, http.MethodGet, "/api/v1/search?q=srchcache", tenantsOnly, nil)
	var sr ports.SearchResponse
	if err := json.Unmarshal(r.Body, &sr); err != nil || r.Status != http.StatusOK {
		t.Fatalf("tenants-only after a both-categories request: %d %s", r.Status, r.Body)
	}
	if len(sr.Persons) != 0 {
		t.Errorf("persons leaked from a cache entry made for a wider caller: %d hits", len(sr.Persons))
	}
}

// bareTenant inserts a pending tenant with no memberships, roles or other
// dependents, through the repository (the path RegisterTenant's tenant insert uses).
func bareTenant(t *testing.T, f hosttest.HTTPFixture, namePrefix string) tenancy.ID {
	t.Helper()
	suffix := ids.NewV7().String()[24:]
	s, err := slug.New(namePrefix + "-" + suffix)
	if err != nil {
		t.Fatalf("slug: %v", err)
	}
	admin, err := email.New(namePrefix + "-" + suffix + "@http.test")
	if err != nil {
		t.Fatalf("email: %v", err)
	}
	id := tenancy.ID(ids.NewV7().String())
	tn, err := tenant.New(id, s, namePrefix+" Pharma", namePrefix, admin, hosttest.TestNow)
	if err != nil {
		t.Fatalf("tenant.New: %v", err)
	}
	if err := adapters.NewTenantRepository(f.Pool, pg.NewTransactor(f.Pool)).Add(t.Context(), tn); err != nil {
		t.Fatalf("add tenant: %v", err)
	}
	return id
}

// No company is ever deleted, so none is hidden from operator search: a
// suspended company is found like an active one (the query no longer filters on
// a status).
func TestHTTP_Search_ReturnsSuspendedTenantsToo(t *testing.T) {
	t.Parallel()
	f := hosttest.NewHTTPFixture(t)
	p := permission.IdentityPermissions
	op := hosttest.MintOperatorJWTExact(t, f, "", []string{p.Platform.TenantsView}, false)

	live := bareTenant(t, f, "srchlive")
	suspended := bareTenant(t, f, "srchsusp")
	repo := adapters.NewTenantRepository(f.Pool, pg.NewTransactor(f.Pool))
	if err := repo.UpdateByID(t.Context(), suspended, func(tn *tenant.Tenant) (bool, error) {
		return true, tn.Suspend("search test", hosttest.TestNow)
	}); err != nil {
		t.Fatalf("transition to suspended: %v", err)
	}

	r := f.AuthedJSON(t, http.MethodGet, "/api/v1/search?q=srch&include=tenants", op, nil)
	if r.Status != http.StatusOK {
		t.Fatalf("search: %d %s", r.Status, r.Body)
	}
	var sr ports.SearchResponse
	if err := json.Unmarshal(r.Body, &sr); err != nil {
		t.Fatalf("decode: %v", err)
	}
	seen := map[string]bool{}
	for _, h := range sr.Tenants {
		seen[h.ID] = true
	}
	if !seen[string(live)] {
		t.Errorf("control: the live tenant %s is missing from the results", live)
	}
	if !seen[string(suspended)] {
		t.Errorf("the suspended tenant %s is missing from the results", suspended)
	}
}
