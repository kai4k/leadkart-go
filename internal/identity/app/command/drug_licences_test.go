package command_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/companylicence"
	"github.com/leadkart/leadkart-go/internal/identity/domain/companylicence/companylicencetest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

func TestDrugLicences_LimitAndDuplicate(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	repo := companylicencetest.NewFakeRepository()
	clock := func() time.Time { return time.Date(2026, 4, 1, 9, 0, 0, 0, time.UTC) }
	add := command.NewAddDrugLicenceHandler(repo, func() companylicence.ID { return companylicence.ID(uuid.NewString()) }, clock)
	edit := command.NewEditDrugLicenceHandler(repo, clock)
	setActive := command.NewSetDrugLicenceActiveHandler(repo, clock)

	tid := tenant.ID(uuid.NewString())
	cmd := func(n int) command.AddDrugLicenceCommand {
		return command.AddDrugLicenceCommand{
			TenantID: tid,
			By:       companylicence.Author{MembershipID: membership.ID(uuid.NewString())},
			Fields: companylicence.Fields{
				Forms: []string{"20B"}, Number: fmt.Sprintf("MH-20B-%05d", n), IssuingStateCode: "27",
				ValidFrom: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
			},
		}
	}

	first, err := add.Handle(ctx, cmd(0))
	require.NoError(t, err)
	_, err = add.Handle(ctx, cmd(0))
	require.ErrorIs(t, err, companylicence.ErrDuplicate)

	second, err := add.Handle(ctx, cmd(1))
	require.NoError(t, err)
	same := command.EditDrugLicenceCommand{TenantID: tid, LicenceID: second, ExpectedVersion: 1, Fields: cmd(0).Fields}
	require.ErrorIs(t, edit.Handle(ctx, same), companylicence.ErrDuplicate)

	change := command.EditDrugLicenceCommand{TenantID: tid, LicenceID: second, ExpectedVersion: 1, Fields: cmd(100).Fields}
	require.NoError(t, edit.Handle(ctx, change))
	require.ErrorIs(t, edit.Handle(ctx, change), companylicence.ErrVersionConflict)

	require.NoError(t, setActive.Handle(ctx, command.SetDrugLicenceActiveCommand{TenantID: tid, LicenceID: first, Active: false}))
	require.NoError(t, setActive.Handle(ctx, command.SetDrugLicenceActiveCommand{TenantID: tid, LicenceID: first, Active: false}), "again is a no-op")
	got, err := repo.GetByID(ctx, tid, first)
	require.NoError(t, err)
	require.False(t, got.Active())
	require.EqualValues(t, 2, got.Version())

	for n := 2; n < companylicence.MaxPerCompany; n++ {
		_, err = add.Handle(ctx, cmd(n))
		require.NoError(t, err)
	}
	_, err = add.Handle(ctx, cmd(companylicence.MaxPerCompany))
	require.ErrorIs(t, err, companylicence.ErrLimit, "inactive licences count")
}
