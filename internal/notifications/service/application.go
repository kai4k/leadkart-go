// Package service builds the Notifications module (ADR 0062): the API host, the worker and the
// component test all wire it here.
package service

import (
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/notifications/adapters"
	"github.com/leadkart/leadkart-go/internal/notifications/app"
	"github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/app/query"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
)

// NewApplication builds the module's commands and queries over its Postgres repository.
func NewApplication(pool *pgxpool.Pool, tx *pg.Transactor, now func() time.Time) app.Application {
	repo := adapters.NewNotificationRepository(pool, tx)
	newID := func() notification.ID { return notification.ID(ids.NewV7().String()) }

	return app.Application{
		Commands: app.Commands{
			CreateNotification: command.NewCreateNotificationHandler(repo, now, newID),
			MarkRead:           command.NewMarkNotificationReadHandler(repo, now),
			Dismiss:            command.NewDismissNotificationHandler(repo, now),
			MarkAllRead:        command.NewMarkAllReadHandler(repo, now),
			SetCategoryMuted:   command.NewSetCategoryMutedHandler(repo, now),
		},
		Queries: app.Queries{
			ListInbox:           query.NewListInboxHandler(repo),
			UnreadCount:         query.NewUnreadCountHandler(repo),
			CategoryPreferences: query.NewCategoryPreferencesHandler(repo),
		},
	}
}
