package ports_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/leadkart/leadkart-go/internal/common/authn"
	"github.com/leadkart/leadkart-go/internal/common/cache"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/jwt"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
	"github.com/redis/go-redis/v9"
)

type oneHitSearchIndex struct{}

func (oneHitSearchIndex) SearchPersons(context.Context, string, int32) ([]query.SearchPersonHit, error) {
	return []query.SearchPersonHit{{ID: "p1"}}, nil
}

func (oneHitSearchIndex) SearchTenants(context.Context, string, int32) ([]query.SearchTenantHit, error) {
	return []query.SearchTenantHit{{ID: "t1", Status: "suspended"}}, nil
}

func platformOperator(perms ...string) *jwt.Claims {
	c := azClaims(perms...)
	c.TenantID, c.TenantSlug, c.IsPlatform = azOther, authn.PlatformTenantSlug, true
	return c
}

// Each category of the omni-search needs its own permission: without ?include= the caller gets
// what they may see, and asking for a category they may not see is a 403 that names it.
func TestSearch_EachCategoryNeedsItsOwnPermission(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions.Platform
	store := miniredis.RunT(t)
	cli := redis.NewClient(&redis.Options{Addr: store.Addr()})
	t.Cleanup(func() { _ = cli.Close() })
	hc, err := cache.New(cache.Config{L1MaxItems: 1000, L2: cli, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hc.Close)
	var a app.Application
	a.Queries.Search = query.NewCachedSearchHandler(query.NewSearchHandler(oneHitSearchIndex{}), hc)

	tenantsOnly, usersOnly := []string{p.TenantsView}, []string{p.UsersView}
	both := []string{p.TenantsView, p.UsersView}
	for _, tc := range []struct {
		name             string
		perms            []string
		include          string
		status           int
		tenants, persons bool
		refused          string
	}{
		{"tenants-only, default", tenantsOnly, "", http.StatusOK, true, false, ""},
		{"tenants-only, include=persons", tenantsOnly, "&include=persons", http.StatusForbidden, false, false, "persons"},
		{"tenants-only, include=both", tenantsOnly, "&include=persons,tenants", http.StatusForbidden, false, false, "persons"},
		{"users-only, default", usersOnly, "", http.StatusOK, false, true, ""},
		{"users-only, include=tenants", usersOnly, "&include=tenants", http.StatusForbidden, false, false, "tenants"},
		{"both, default", both, "", http.StatusOK, true, true, ""},
		{"both, include=Persons, tenants", both, "&include=Persons,%20tenants", http.StatusOK, true, true, ""},
		{"neither", nil, "", http.StatusForbidden, false, false, ""},
		{"unknown category", both, "&include=roles", http.StatusBadRequest, false, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := azServeApp(t, a, platformOperator(tc.perms...), http.MethodGet, "/api/v1/search?q=srch"+tc.include, "")
			if rec.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", rec.Code, tc.status, rec.Body)
			}
			if tc.status == http.StatusOK {
				var res ports.SearchResponse
				if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
					t.Fatal(err)
				}
				if (len(res.Tenants) == 1) != tc.tenants || (len(res.Persons) == 1) != tc.persons || res.Tenants == nil || res.Persons == nil {
					t.Errorf("tenants/persons = %v/%v, want %v/%v and never null: %s", res.Tenants, res.Persons, tc.tenants, tc.persons, rec.Body)
				}
			}
			if tc.refused != "" && !strings.Contains(rec.Body.String(), tc.refused) {
				t.Errorf("403 does not name %q: %s", tc.refused, rec.Body)
			}
		})
	}
}

// ADR 0053: there is no public sign-up; only a platform operator with platform.tenants.create
// registers a company.
func TestRegisterTenant_IsOperatorOnly(t *testing.T) {
	t.Parallel()
	p := permission.IdentityPermissions
	for _, tc := range []struct {
		name   string
		claims *jwt.Claims
		passes bool
	}{
		{"company tenant.admin", azClaims(p.Meta.TenantAdmin), false},
		{"company member holding the permission", azClaims(p.Platform.TenantsCreate), false},
		{"operator without it", platformOperator(p.Platform.TenantsView), false},
		{"operator with it", platformOperator(p.Platform.TenantsCreate), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := azServe(t, tc.claims, http.MethodPost, "/api/v1/tenants", "{")
			if tc.passes != gatePassed(rec.Code) || (!tc.passes && rec.Code != http.StatusForbidden) {
				t.Errorf("status %d, want gate pass %v: %s", rec.Code, tc.passes, rec.Body)
			}
		})
	}
}
