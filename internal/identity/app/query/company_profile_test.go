package query_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant/tenanttest"
)

func TestCompanyProfileHandler_AnswersTheCompanyAsRecorded(t *testing.T) {
	t.Parallel()
	tn := newFullyPopulatedTenant(t)

	got, err := query.NewCompanyProfileHandler(companiesWith(t, tn)).Handle(t.Context(), query.CompanyProfileQuery{TenantID: tn.ID()})

	require.NoError(t, err)
	assert.Equal(t, tn.LegalName(), got.LegalName)
	assert.Equal(t, "Acme Pharma", got.DisplayName)
	assert.Equal(t, "29", got.StateCode)
	assert.Equal(t, tn.AdminContact().Address().Street(), got.Street)
	assert.Equal(t, tn.Statutory().GST().String(), got.GSTIN)
	assert.Equal(t, tn.Statutory().PAN().String(), got.PAN)
}

func TestCompanyProfileHandler_RefusesAZeroCompany(t *testing.T) {
	t.Parallel()
	_, err := query.NewCompanyProfileHandler(tenanttest.NewFakeRepository()).Handle(t.Context(), query.CompanyProfileQuery{})
	require.Error(t, err)
}
