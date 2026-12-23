package query_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/companylicence/companylicencetest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant/tenanttest"
)

// C3-3: the operator's companies list pages by keyset, puts the platform company on top of the first page
// only, filters by status and by name, and counts per status on the first page only.
func TestListTenantsPage(t *testing.T) {
	t.Parallel()
	repo := tenanttest.NewFakeRepository()
	for _, tn := range []*tenant.Tenant{
		newTenant(t, tenancy.ID("00000000-0000-7000-8000-000000000001"), tenancy.PlatformSlug),
		newTenant(t, tenancy.ID("00000000-0000-7000-8000-000000000002"), "shree-lifecare"),
		newTenant(t, tenancy.ID("00000000-0000-7000-8000-000000000003"), "sai-pharma"),
		newTenant(t, tenancy.ID("00000000-0000-7000-8000-000000000004"), "beta-pharma"),
	} {
		require.NoError(t, repo.Add(t.Context(), tn))
	}
	h := query.NewListTenantsPageHandler(repo, companylicencetest.NewFakeRepository(), licenceClock)

	first, err := h.Handle(t.Context(), query.ListTenantsPageQuery{PageSize: 2})
	require.NoError(t, err)
	require.Len(t, first.Page.Items, 3, "the platform company rides on top of the first page of two")
	require.Equal(t, tenancy.PlatformSlug, first.Page.Items[0].Slug)
	require.True(t, first.Page.HasMore)
	require.NotNil(t, first.Counts)
	require.EqualValues(t, 4, first.Counts.Active+first.Counts.Pending+first.Counts.Suspended)

	cursor, err := pagination.Decode(first.Page.NextCursor, pagination.BindPlatform(pagination.ListIdentityTenants))
	require.NoError(t, err)
	second, err := h.Handle(t.Context(), query.ListTenantsPageQuery{PageSize: 2, Cursor: cursor})
	require.NoError(t, err)
	require.Len(t, second.Page.Items, 1, "the third and last of the others, no repeat, no platform company")
	require.NotEqual(t, tenancy.PlatformSlug, second.Page.Items[0].Slug)
	require.False(t, second.Page.HasMore)
	require.Nil(t, second.Counts, "the counts ride the first page only")

	named, err := h.Handle(t.Context(), query.ListTenantsPageQuery{Query: "SAI-pha"})
	require.NoError(t, err)
	require.Len(t, named.Page.Items, 1, "a name search is case-insensitive and finds the one company (the platform company does not match)")
	require.Equal(t, "sai-pharma", named.Page.Items[0].Slug)

	platform, err := h.Handle(t.Context(), query.ListTenantsPageQuery{Query: "platf"})
	require.NoError(t, err)
	require.Len(t, platform.Page.Items, 1, "the platform company is searchable too")
	require.Equal(t, tenancy.PlatformSlug, platform.Page.Items[0].Slug)

	suspended := tenant.StatusSuspended
	none, err := h.Handle(t.Context(), query.ListTenantsPageQuery{Status: &suspended})
	require.NoError(t, err)
	require.Empty(t, none.Page.Items)
	require.NotNil(t, none.Counts, "the chips stay the whole platform's whatever the filter is")
}
