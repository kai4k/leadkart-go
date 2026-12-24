//go:build integration

package adapters_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/adapters"
	"github.com/leadkart/leadkart-go/internal/identity/domain/companylicence"
)

// SQL-contract: the unique licence number, the per-company limit and tenant scoping.
func TestCompanyLicenceRepository_LimitDuplicateAndTenantIsolation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	tx := pg.NewTransactor(repoFixture(t))
	tenants := adapters.NewTenantRepository(repoFixture(t), tx)
	repo := adapters.NewCompanyLicenceRepository(tx)
	own, other := seedTenant(t, tenants), seedTenant(t, tenants)
	at := time.Date(2026, 4, 1, 9, 0, 0, 0, time.UTC)
	licence := func(n int) *companylicence.Licence {
		l, err := companylicence.New(companylicence.ID(uuid.NewString()), own.ID(), companylicence.Fields{
			Forms: []string{"20B"}, Number: fmt.Sprintf("MH-20B-%05d", n), IssuingStateCode: "27",
			ValidFrom: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		}, companylicence.Author{MembershipID: memberid.ID(uuid.NewString())}, at)
		require.NoError(t, err)
		return l
	}

	first := licence(0)
	require.NoError(t, repo.Add(ctx, first))
	require.ErrorIs(t, repo.Add(ctx, licence(0)), companylicence.ErrDuplicate)
	second := licence(1)
	require.NoError(t, repo.Add(ctx, second))
	require.ErrorIs(t, repo.UpdateByID(ctx, own.ID(), second.ID(), func(l *companylicence.Licence) (bool, error) {
		return true, l.Edit(companylicence.Fields{
			Forms: []string{"20B"}, Number: first.Number().String(), IssuingStateCode: "27",
			ValidFrom: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		}, at)
	}), companylicence.ErrDuplicate)

	_, err := repo.GetByID(ctx, other.ID(), first.ID())
	require.ErrorIs(t, err, companylicence.ErrNotFound)
	theirs, err := repo.ListByTenant(ctx, other.ID())
	require.NoError(t, err)
	require.Empty(t, theirs)

	// An inactive licence still counts toward the limit.
	require.NoError(t, repo.UpdateByID(ctx, own.ID(), first.ID(), func(l *companylicence.Licence) (bool, error) {
		return l.Deactivate(at), nil
	}))
	for n := 2; n < companylicence.MaxPerCompany; n++ {
		require.NoError(t, repo.Add(ctx, licence(n)))
	}
	require.ErrorIs(t, repo.Add(ctx, licence(companylicence.MaxPerCompany)), companylicence.ErrLimit)
}
