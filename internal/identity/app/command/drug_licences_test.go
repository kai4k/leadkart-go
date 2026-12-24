package command_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/app/command"
	"github.com/leadkart/leadkart-go/internal/identity/domain/companylicence"
	"github.com/leadkart/leadkart-go/internal/identity/domain/companylicence/companylicencetest"
)

// The handlers' own part: an edit is applied only to the version the caller read, and activation is saved.
func TestDrugLicences_EditChecksTheVersionAndActivationIsSaved(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	repo := companylicencetest.NewFakeRepository()
	clock := func() time.Time { return time.Date(2026, 4, 1, 9, 0, 0, 0, time.UTC) }
	add := command.NewAddDrugLicenceHandler(repo, func() companylicence.ID { return companylicence.ID(uuid.NewString()) }, clock)
	tid := tenancy.ID(uuid.NewString())
	fields := companylicence.Fields{
		Forms: []string{"20B"}, Number: "MH-20B-00001", IssuingStateCode: "27",
		ValidFrom: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	id, err := add.Handle(ctx, command.AddDrugLicenceCommand{TenantID: tid, Fields: fields, By: companylicence.Author{MembershipID: memberid.ID(uuid.NewString())}})
	require.NoError(t, err)

	edit := command.NewEditDrugLicenceHandler(repo, clock)
	fields.Number = "MH-20B-00002"
	change := command.EditDrugLicenceCommand{TenantID: tid, LicenceID: id, ExpectedVersion: 1, Fields: fields}
	require.NoError(t, edit.Handle(ctx, change))
	require.ErrorIs(t, edit.Handle(ctx, change), companylicence.ErrVersionConflict)

	setActive := command.NewSetDrugLicenceActiveHandler(repo, clock)
	require.NoError(t, setActive.Handle(ctx, command.SetDrugLicenceActiveCommand{TenantID: tid, LicenceID: id, Active: false}))
	got, err := repo.GetByID(ctx, tid, id)
	require.NoError(t, err)
	require.False(t, got.Active())
}
