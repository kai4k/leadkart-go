//go:build integration

package hosttest

import (
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/host"
	notificationscommand "github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
)

// seedNotification creates one unread notification for a membership through the
// notifications command, the same path the subscribers use.
func (f HTTPFixture) SeedNotification(t *testing.T, tenantID, membershipID, title string) {
	t.Helper()
	notif := host.WireNotifications(DepsOf(f.Pool, time.Now))
	if _, err := notif.Commands.CreateNotification.Handle(t.Context(), notificationscommand.CreateNotificationCommand{
		TenantID:              tenancy.ID(tenantID),
		RecipientMembershipID: memberid.ID(membershipID),
		Category:              notification.CategoryReminder,
		Title:                 title,
	}); err != nil {
		t.Fatalf("seed notification: %v", err)
	}
}
