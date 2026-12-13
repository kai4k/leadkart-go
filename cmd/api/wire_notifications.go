// wire_notifications.go — the composition root of the Notifications inbox (BRD §6.9).

package main

import (
	"github.com/leadkart/leadkart-go/internal/common/ids"

	notificationsadapters "github.com/leadkart/leadkart-go/internal/notifications/adapters"
	notificationsapp "github.com/leadkart/leadkart-go/internal/notifications/app"
	notificationscommand "github.com/leadkart/leadkart-go/internal/notifications/app/command"
	notificationsquery "github.com/leadkart/leadkart-go/internal/notifications/app/query"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
)

// wireNotifications wires the Notifications module per BRD §6.9. The HTTP
// inbox (this app) is the read + self-service-action side; the cross-module
// fan-out subscribers live in cmd/worker.
func wireNotifications(deps hostDeps) notificationsapp.Application {
	now := deps.Now
	repo := notificationsadapters.NewNotificationRepository(deps.Pool, deps.Tx)
	newID := func() notification.ID { return notification.ID(ids.NewV7().String()) }

	return notificationsapp.Application{
		Commands: notificationsapp.Commands{
			CreateNotification: notificationscommand.NewCreateNotificationHandler(repo, now, newID),
			MarkRead:           notificationscommand.NewMarkNotificationReadHandler(repo, now),
			Dismiss:            notificationscommand.NewDismissNotificationHandler(repo, now),
			MarkAllRead:        notificationscommand.NewMarkAllReadHandler(repo, now),
		},
		Queries: notificationsapp.Queries{
			ListInbox:   notificationsquery.NewListInboxHandler(repo),
			UnreadCount: notificationsquery.NewUnreadCountHandler(repo),
		},
	}
}
