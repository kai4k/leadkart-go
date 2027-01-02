// Package query holds the Notifications CQRS query handlers. Strict CQRS:
// handlers return flat read-model Views, never the aggregate
// (TestArch_QueryHandlersReturnReadModelsNotAggregates).
package query

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
)

// NotificationView is the flat read model for the inbox.
type NotificationView struct {
	ID               string
	Category         string
	Title            string
	Body             string
	State            string
	SourceModule     string
	SourceEntityType string
	SourceEntityID   string
	DeepLink         string
	// TargetKind / TargetID are the record or page the notification is about (INB-C2, notification.TargetOf);
	// both empty when there is none.
	TargetKind     string
	TargetID       string
	CreatedAtUTC   time.Time
	ReadAtUTC      *time.Time
	DismissedAtUTC *time.Time
}

func projectNotification(n *notification.Notification) NotificationView {
	target, _ := n.Target()
	return NotificationView{
		TargetKind:       target.Kind,
		TargetID:         target.ID,
		ID:               n.ID().String(),
		Category:         n.Category().String(),
		Title:            n.Title(),
		Body:             n.Body(),
		State:            n.State().String(),
		SourceModule:     n.SourceModule(),
		SourceEntityType: n.SourceEntityType(),
		SourceEntityID:   n.SourceEntityID(),
		DeepLink:         n.DeepLink(),
		CreatedAtUTC:     n.CreatedAt().UTC(),
		ReadAtUTC:        n.ReadAt(),
		DismissedAtUTC:   n.DismissedAt(),
	}
}

// ListInboxQuery requests the recipient's paginated inbox.
type ListInboxQuery struct {
	TenantID              tenancy.ID
	RecipientMembershipID memberid.ID
	Filter                notification.ListFilter
	Cursor                pagination.Cursor
	PageSize              int
}

// ListInboxHandler returns the recipient's inbox as read-model Views.
type ListInboxHandler struct {
	repo InboxLister
}

// NewListInboxHandler wires the handler.
func NewListInboxHandler(repo InboxLister) ListInboxHandler {
	return ListInboxHandler{repo: repo}
}

// Handle returns the inbox page projected to Views.
func (h ListInboxHandler) Handle(ctx context.Context, q ListInboxQuery) (pagination.Page[NotificationView], error) {
	page, err := h.repo.ListPageForRecipient(ctx, q.TenantID, q.RecipientMembershipID, q.Filter, q.Cursor, pagination.ClampPageSize(q.PageSize))
	if err != nil {
		return pagination.Page[NotificationView]{}, fmt.Errorf("list inbox: %w", err)
	}
	views := make([]NotificationView, 0, len(page.Items))
	for _, n := range page.Items {
		views = append(views, projectNotification(n))
	}
	return pagination.Page[NotificationView]{Items: views, HasMore: page.HasMore, NextCursor: page.NextCursor}, nil
}

// UnreadCountQuery requests the recipient's unread badge count.
type UnreadCountQuery struct {
	TenantID              tenancy.ID
	RecipientMembershipID memberid.ID
}

// UnreadCountHandler returns the unread count.
type UnreadCountHandler struct {
	repo UnreadCounter
}

// NewUnreadCountHandler wires the handler.
func NewUnreadCountHandler(repo UnreadCounter) UnreadCountHandler {
	return UnreadCountHandler{repo: repo}
}

// UnreadView is the badge count and the newest notification, so a poll can tell an arrival from a rise.
type UnreadView struct {
	Count    int64
	LatestID string
}

// Handle returns the recipient's unread count and newest notification.
func (h UnreadCountHandler) Handle(ctx context.Context, q UnreadCountQuery) (UnreadView, error) {
	n, err := h.repo.CountUnreadForRecipient(ctx, q.TenantID, q.RecipientMembershipID)
	if err != nil {
		return UnreadView{}, fmt.Errorf("unread count: %w", err)
	}
	latest, err := h.repo.LatestIDForRecipient(ctx, q.TenantID, q.RecipientMembershipID)
	if err != nil {
		return UnreadView{}, fmt.Errorf("unread count: %w", err)
	}
	return UnreadView{Count: n, LatestID: latest}, nil
}
