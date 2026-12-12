package command_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/companysettings/app/command"
	"github.com/leadkart/leadkart-go/internal/companysettings/domain/commercesettings/commercesettingstest"
)

func TestNewSeedSettingsHandler_PanicsOnNilNow(t *testing.T) {
	t.Parallel()
	require.Panics(t, func() { command.NewSeedSettingsHandler(commercesettingstest.NewFakeRepository(), nil) })
}

// A redelivered tenant_registered event changes nothing: the second and third seeds acknowledge and
// the version, the history and the events stay those of the first.
func TestSeedSettings_IdempotentOnRedelivery(t *testing.T) {
	t.Parallel()
	repo := commercesettingstest.NewFakeRepository()
	h := command.NewSeedSettingsHandler(repo, now)

	first, err := h.Handle(t.Context(), command.SeedSettingsCommand{TenantID: tenantID})
	require.NoError(t, err)
	require.False(t, first.AlreadyExisted)
	for range 2 {
		again, err := h.Handle(t.Context(), command.SeedSettingsCommand{TenantID: tenantID})
		require.NoError(t, err)
		require.True(t, again.AlreadyExisted)
	}
	require.EqualValues(t, 1, repo.Store[tenantID].Version)
	require.Len(t, repo.DrainedEvents, 1)

	_, err = h.Handle(t.Context(), command.SeedSettingsCommand{})
	require.Error(t, err, "a tenant is required")
}
