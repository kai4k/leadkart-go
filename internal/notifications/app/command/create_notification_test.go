package command_test

import (
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification/notificationtest"
	"github.com/stretchr/testify/require"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

var fixedNow = time.Date(2026, 6, 14, 12, 0, 0, 0, time.UTC)

func fixedClock() time.Time              { return fixedNow }
func newNotificationID() notification.ID { return notification.ID(ids.NewV7().String()) }

func newTenantID(t *testing.T) tenancy.ID { t.Helper(); return tenancy.ID(ids.NewV7().String()) }
func newMembershipID(t *testing.T) memberid.ID {
	t.Helper()
	return memberid.ID(ids.NewV7().String())
}

func sourcedCmd(tid tenancy.ID, recipient memberid.ID, entityID string) command.CreateNotificationCommand {
	return command.CreateNotificationCommand{
		TenantID:              tid,
		RecipientMembershipID: recipient,
		Category:              notification.CategoryOrderConfirmed,
		Title:                 "Order confirmed",
		SourceModule:          "orders",
		SourceEntityType:      "order",
		SourceEntityID:        entityID,
		DeepLink:              "/orders/" + entityID,
	}
}

func TestCreateNotification_PersistsAndIsDedupedOnReplay(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	h := command.NewCreateNotificationHandler(repo, fixedClock, newNotificationID)
	tid := newTenantID(t)
	recipient := newMembershipID(t)
	entityID := ids.NewV7().String()

	res, err := h.Handle(t.Context(), sourcedCmd(tid, recipient, entityID))
	require.NoError(t, err)
	require.True(t, res.Created)
	require.Len(t, repo.Store, 1)

	// Replay of the same source event within the dedup window → no new row.
	res2, err := h.Handle(t.Context(), sourcedCmd(tid, recipient, entityID))
	require.NoError(t, err)
	require.False(t, res2.Created, "dedup window must suppress the replay")
	require.Len(t, repo.Store, 1)
}

func TestInboxActions_AnotherRecipientsNoticeIsNotFound(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	create := command.NewCreateNotificationHandler(repo, fixedClock, newNotificationID)
	tid := newTenantID(t)
	res, err := create.Handle(t.Context(), sourcedCmd(tid, newMembershipID(t), ids.NewV7().String()))
	require.NoError(t, err)

	mark := command.NewMarkNotificationReadHandler(repo, fixedClock)
	err = mark.Handle(t.Context(), command.MarkNotificationReadCommand{
		TenantID: tid, NotificationID: res.NotificationID, RecipientMembershipID: newMembershipID(t), // someone else
	})
	require.ErrorIs(t, err, notification.ErrNotFound, "must not leak another recipient's notification")
	err = command.NewDismissNotificationHandler(repo, fixedClock).Handle(t.Context(), command.DismissNotificationCommand{
		TenantID: tid, NotificationID: res.NotificationID, RecipientMembershipID: newMembershipID(t),
	})
	require.ErrorIs(t, err, notification.ErrNotFound)
}

// A composed title or body longer than its column is cut, not refused: a refusal is retried and
// dead-lettered, and the recipient is never told. Both are counted in characters.
func TestCreateNotification_CutsAComposedTextToItsColumn(t *testing.T) {
	t.Parallel()
	repo := notificationtest.NewFakeRepository()
	cmd := sourcedCmd(newTenantID(t), newMembershipID(t), ids.NewV7().String())
	cmd.Title = "New task: " + strings.Repeat("क", 200)
	cmd.Body = strings.Repeat("क", 2001)

	res, err := command.NewCreateNotificationHandler(repo, fixedClock, newNotificationID).Handle(t.Context(), cmd)

	require.NoError(t, err)
	n := repo.Store[res.NotificationID]
	require.Equal(t, 200, utf8.RuneCountInString(n.Title()))
	require.Equal(t, 2000, utf8.RuneCountInString(n.Body()))
}
