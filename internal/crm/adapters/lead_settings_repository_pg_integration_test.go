//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the shared test Postgres.
// arch-test:no-synctest — a real Postgres can't be virtualised by synctest.
package adapters_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/domain/leadsettings"
)

// Settings are added once, updated under a lock, and the web form key finds its company without one named.
// SQL-contract: crm.lead_settings insert conflict, jsonb round trip and the cross-tenant web form key lookup under FORCE RLS.
func TestLeadSettingsRepository_AddUpdateAndFindByWebFormKey(t *testing.T) {
	t.Parallel()
	pool := crmRepoFixture(t)
	repo := adapters.NewLeadSettingsRepository(pool, pg.NewTransactor(pool))
	tid := tenancy.ID(ids.NewV7().String())
	ctx := withTenantCtxFromString(t.Context(), tid.String())
	by, now := uuid.NewString(), time.Date(2027, 1, 2, 9, 0, 0, 0, time.UTC)

	_, err := repo.GetByTenant(ctx, tid)
	require.ErrorIs(t, err, leadsettings.ErrNotFound)
	require.ErrorIs(t, repo.UpdateByID(ctx, tid, func(*leadsettings.Settings) error { return nil }), leadsettings.ErrNotFound)

	s, err := leadsettings.New(tid)
	require.NoError(t, err)
	require.NoError(t, s.Replace(leadsettings.Input{
		MatureAfterDays: 30, WebFormEnabled: true, WebFormTitle: "Enquire",
		CustomFields: []leadsettings.CustomField{{Label: "Doctor", Active: true}},
	}, uuid.NewString, by, now))
	require.NoError(t, repo.Add(ctx, s))
	require.ErrorIs(t, repo.Add(ctx, s), leadsettings.ErrExists)

	got, err := repo.GetByTenant(ctx, tid)
	require.NoError(t, err)
	require.Equal(t, s.Values(), got.Values())
	require.Equal(t, 1, got.Version())
	require.Equal(t, by, got.UpdatedByMembershipID())
	require.True(t, now.Equal(got.UpdatedAt()))

	owner, err := repo.GetTenantByWebFormKey(t.Context(), s.WebFormKey())
	require.NoError(t, err)
	require.Equal(t, tid, owner)

	require.NoError(t, repo.UpdateByID(ctx, tid, func(s *leadsettings.Settings) error {
		return s.Replace(leadsettings.Input{MatureAfterDays: 45, CustomFields: s.CustomFields()}, uuid.NewString, by, now.Add(time.Hour))
	}))
	got, err = repo.GetByTenant(ctx, tid)
	require.NoError(t, err)
	require.Equal(t, 45, got.MatureAfterDays())
	require.Empty(t, got.WebFormKey())
	require.Equal(t, 2, got.Version())
	_, err = repo.GetTenantByWebFormKey(t.Context(), s.WebFormKey())
	require.ErrorIs(t, err, leadsettings.ErrNotFound)
}
