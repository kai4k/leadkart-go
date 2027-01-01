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
	"github.com/leadkart/leadkart-go/internal/identity/integrationevents"
)

// SQL-contract: the scan reads active licences ending inside the window, across companies, and its
// event goes to the outbox.
func TestDrugLicenceExpiryRepository_ListsTheWindowAndEmits(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	tx := pg.NewTransactor(repoFixture(t))
	tenants := adapters.NewTenantRepository(repoFixture(t), tx)
	licences := adapters.NewCompanyLicenceRepository(tx)
	own := seedTenant(t, tenants)
	at := time.Date(2026, 4, 1, 9, 0, 0, 0, time.UTC)
	from, to := time.Date(2031, 5, 1, 0, 0, 0, 0, time.UTC), time.Date(2031, 6, 30, 0, 0, 0, 0, time.UTC)
	add := func(n int, end time.Time, active bool) string {
		l, err := companylicence.New(companylicence.ID(uuid.NewString()), own.ID(), companylicence.Fields{
			Forms: []string{"20B"}, Number: fmt.Sprintf("MH-20B-%05d", n), IssuingStateCode: "27",
			ValidFrom: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), ValidTo: &end,
		}, companylicence.Author{MembershipID: memberid.ID(uuid.NewString())}, at)
		require.NoError(t, err)
		require.NoError(t, licences.Add(ctx, l))
		if !active {
			require.NoError(t, licences.UpdateByID(ctx, own.ID(), l.ID(), func(l *companylicence.Licence) (bool, error) {
				return l.Deactivate(at), nil
			}))
		}
		return l.ID().String()
	}
	first := add(1, from, true)
	last := add(2, to, true)
	add(3, to.AddDate(0, 0, 1), true)
	add(4, from.AddDate(0, 0, -1), true)
	add(5, to, false)

	repo := adapters.NewDrugLicenceExpiryRepository(tx)
	rows, err := repo.ListExpiring(ctx, from, to)
	require.NoError(t, err)
	var got []string
	for _, r := range rows {
		if r.TenantID.String() == own.ID().String() {
			got = append(got, r.LicenceID.String())
		}
	}
	require.Equal(t, []string{first, last}, got)

	tid := uuid.MustParse(own.ID().String())
	require.NoError(t, repo.Emit(ctx, integrationevents.DrugLicenceExpiringV1{
		TenantIDClaim: tid, LicenceID: uuid.MustParse(first), Number: "MH-20B-00001", ValidTo: from, OccurredAtUTC: at,
	}))
}
