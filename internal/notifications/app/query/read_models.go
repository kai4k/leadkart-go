package query

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
)

// The read models the inbox handlers read through (a one-method model is a …er). Each names only the
// one read its handler makes, so a handler cannot reach the Repository's writes; the pg repository
// binds to them at the composition root (TestArch_QueryHandlersReadThroughReadModels).

// InboxLister lists a page of a recipient's inbox.
type InboxLister interface {
	ListPageForRecipient(ctx context.Context, tenantID tenant.ID, recipient membership.ID, filter notification.ListFilter, cursor pagination.Cursor, pageSize int) (pagination.Page[*notification.Notification], error)
}

// UnreadCounter counts a recipient's unread notifications.
type UnreadCounter interface {
	CountUnreadForRecipient(ctx context.Context, tenantID tenant.ID, recipient membership.ID) (int64, error)
}
