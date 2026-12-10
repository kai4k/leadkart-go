package bridges

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/email"
	"github.com/leadkart/leadkart-go/internal/common/slug"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant/tenanttest"
)

// The Home reads the company profile's gaps from the tenant's own rule (Tenant.MissingFields), never a
// copy of it: a company created with only its name misses every statutory and contact field.
func TestCompanyGaps_AreTheTenantsMissingFields(t *testing.T) {
	t.Parallel()
	repo := tenanttest.NewFakeRepository()
	s, err := slug.New("acme-pharma")
	require.NoError(t, err)
	admin, err := email.New("admin@acme.test")
	require.NoError(t, err)
	tn, err := tenant.New(tenant.ID("0190a000-0000-7000-8000-00000000c0de"), s, "Acme Pharma Pvt Ltd", "Acme", admin,
		time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), tn))

	got, err := CompanyGaps{Tenants: repo}.CompanyGaps(t.Context(), tenancy.ID(tn.ID().String()))
	require.NoError(t, err)
	require.Equal(t, tn.MissingFields(), got)
	require.Equal(t, completeness.GapOf(completeness.KindCompany, tenant.FieldGSTIN), got[0])

	_, err = CompanyGaps{Tenants: repo}.CompanyGaps(t.Context(), tenancy.ID("0190a000-0000-7000-8000-00000000dead"))
	require.ErrorIs(t, err, tenant.ErrNotFound)
}
