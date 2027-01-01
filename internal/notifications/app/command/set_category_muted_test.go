package command_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification/notificationtest"
)

func TestCreateNotification_MutedCategoryIsNotStored(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	create := command.NewCreateNotificationHandler(repo, fixedClock, newNotificationID)
	mute := command.NewSetCategoryMutedHandler(repo, fixedClock)
	tid, recipient := newTenantID(t), newMembershipID(t)
	set := func(muted bool) {
		t.Helper()
		require.NoError(t, mute.Handle(t.Context(), command.SetCategoryMutedCommand{
			TenantID: tid, MembershipID: recipient, Category: notification.CategoryOrderConfirmed, Muted: muted,
		}))
	}

	set(true)
	res, err := create.Handle(t.Context(), sourcedCmd(tid, recipient, ids.NewV7().String()))
	require.NoError(t, err)
	require.False(t, res.Created)
	require.Empty(t, repo.Store)

	// Another member of the same company still gets it.
	res, err = create.Handle(t.Context(), sourcedCmd(tid, newMembershipID(t), ids.NewV7().String()))
	require.NoError(t, err)
	require.True(t, res.Created)

	set(false)
	res, err = create.Handle(t.Context(), sourcedCmd(tid, recipient, ids.NewV7().String()))
	require.NoError(t, err)
	require.True(t, res.Created)
}

func TestSetCategoryMuted_SecurityNoticesCannotBeMuted(t *testing.T) {
	t.Parallel()
	h := command.NewSetCategoryMutedHandler(notificationtest.NewFakeRepository(), fixedClock)
	for _, c := range []notification.Category{
		notification.CategoryAccountSecurity, notification.CategoryEmailChange,
		notification.CategoryMemberSignedInElsewhere, "nonsense",
	} {
		err := h.Handle(t.Context(), command.SetCategoryMutedCommand{
			TenantID: newTenantID(t), MembershipID: newMembershipID(t), Category: c, Muted: true,
		})
		require.ErrorIs(t, err, notification.ErrInvalid, c)
	}
}
