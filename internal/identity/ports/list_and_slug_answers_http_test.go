package ports_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/slug"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/companylicence/companylicencetest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant/tenanttest"
	"github.com/leadkart/leadkart-go/internal/identity/ports"
)

// addAcme stores the company "acme" under azTenant.
func addAcme(t *testing.T, repo *tenanttest.FakeRepository) {
	t.Helper()
	s, err := slug.New("acme")
	require.NoError(t, err)
	addr, err := email.New("admin@example.test")
	require.NoError(t, err)
	tn, err := tenant.New(tenancy.ID(azTenant), s, "Acme Pharma Pvt Ltd", "Acme", addr, lookupClock())
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), tn))
}

// Slugs are guessable, so another company's slug and a missing one must answer the same bytes (ADR 0044).
func TestSlugLookup_OthersSlugAnswersAsAMissingOneAndABadSlugIsRefused(t *testing.T) {
	t.Parallel()
	repo := tenanttest.NewFakeRepository()
	addAcme(t, repo)
	var a app.Application
	a.Queries.GetTenantBySlug = query.NewGetTenantBySlugHandler(repo, companylicencetest.NewFakeRepository(), lookupClock)
	claims := azClaims(permission.IdentityPermissions.Tenants.View)
	claims.TenantID = azOther
	get := func(slugText string) (int, string) {
		rec := azServeApp(t, a, claims, http.MethodGet, "/api/v1/tenants?slug="+slugText, "")
		return rec.Code, rec.Body.String()
	}

	others, othersBody := get("acme")
	missing, missingBody := get("no-such-company")
	require.Equal(t, http.StatusOK, others, othersBody)
	require.Equal(t, missing, others)
	require.Equal(t, missingBody, othersBody)

	code, body := get("has%20space")
	require.Equal(t, http.StatusBadRequest, code, body)
	require.Contains(t, body, ports.ErrCodeInvalidSlug)
}

// The requester's own history is newest first only; the list table refuses the other direction before any query runs.
func TestPermissionRequests_RequesterViewRefusesOldestFirst(t *testing.T) {
	t.Parallel()
	rec := azServeApp(t, app.Application{}, azClaims(permission.IdentityPermissions.Meta.RequestPermissionElevation), http.MethodGet, "/api/v1/permission-requests?role=requester&sort=created:asc", "")
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "sort_not_offered")
}
