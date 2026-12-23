package query_test

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant/tenanttest"
)

func TestCompanyProfileHandler_AnswersTheCompanyAsRecorded(t *testing.T) {
	t.Parallel()
	tn := newFullyPopulatedTenant(t)

	got, err := query.NewCompanyProfileHandler(companiesWith(t, tn)).Handle(t.Context(), query.CompanyProfileQuery{TenantID: tn.ID()})

	require.NoError(t, err)
	assert.Equal(t, "Acme Pharma Pvt Ltd", got.LegalName)
	assert.Equal(t, "Acme Pharma", got.DisplayName)
	assert.Equal(t, "29", got.StateCode)
	assert.Equal(t, "12 MG Road", got.Street)
	assert.Equal(t, "29ABCPE1234F1Z5", got.GSTIN)
	assert.Equal(t, "ABCPE1234F", got.PAN)
}

func TestCompanyNameAndIdentity_ProjectTheDisplayNameAndSlug(t *testing.T) {
	t.Parallel()
	tn := newFullyPopulatedTenant(t)
	companies := companiesWith(t, tn)

	name, err := query.NewCompanyNameHandler(companies).Handle(t.Context(), query.CompanyNameQuery{TenantID: tn.ID()})
	require.NoError(t, err)
	assert.Equal(t, "Acme Pharma", name)

	id, err := query.NewCompanyIdentityHandler(companies).Handle(t.Context(), query.CompanyIdentityQuery{TenantID: tn.ID()})
	require.NoError(t, err)
	assert.Equal(t, "Acme Pharma", id.DisplayName)
	assert.Equal(t, testTenantSlugStr, id.Slug)
	assert.Equal(t, testTenantID, id.ID)
}

func TestCompanyIdentity_UnknownCompanyIsNotFound(t *testing.T) {
	t.Parallel()
	_, err := query.NewCompanyIdentityHandler(tenanttest.NewFakeRepository()).Handle(t.Context(), query.CompanyIdentityQuery{TenantID: testTenantID})
	if !errors.Is(err, tenant.ErrNotFound) {
		t.Fatalf("err = %v, want tenant.ErrNotFound", err)
	}
}

func TestCompanyProfileHandler_RefusesAZeroCompany(t *testing.T) {
	t.Parallel()
	_, err := query.NewCompanyProfileHandler(tenanttest.NewFakeRepository()).Handle(t.Context(), query.CompanyProfileQuery{})
	require.Error(t, err)
}
