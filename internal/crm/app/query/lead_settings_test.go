package query_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/leadsettings"
)

type storedSettings map[tenancy.ID]*leadsettings.Settings

func (s storedSettings) GetByTenant(_ context.Context, tid tenancy.ID) (*leadsettings.Settings, error) {
	if v, ok := s[tid]; ok {
		return v, nil
	}
	return nil, leadsettings.ErrNotFound
}

func TestGetLeadSettings_ACompanyThatNeverSavedHasTheDefaults(t *testing.T) {
	t.Parallel()
	got, err := query.NewGetLeadSettingsHandler(storedSettings{}).Handle(t.Context(), testTenantID)
	require.NoError(t, err)
	require.Equal(t, leadsettings.DefaultMatureAfterDays, got.MatureAfterDays)
	require.Empty(t, got.WebFormKey)
	require.NotNil(t, got.CustomFields)
	require.Zero(t, got.Version)
}
