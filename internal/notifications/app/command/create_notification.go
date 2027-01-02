// Package command holds the Notifications CQRS command handlers. Per ADR 0047
// boundary discipline: handlers depend only on the domain repository interface
// + an injected clock + ID factory — never pgx or a concrete adapter.
package command

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
)

// CreateNotificationCommand creates one user-facing notification. Sourced
// almost exclusively by the cross-module subscribers (subscriber-decides);
// manual creation via HTTP is rare but supported.
type CreateNotificationCommand struct {
	TenantID              tenancy.ID
	RecipientMembershipID memberid.ID
	Category              notification.Category
	Title                 string
	Body                  string
	SourceModule          string
	SourceEntityType      string
	SourceEntityID        string
	// SourceEventID is set by a source that may tell the same thing again: one notice per event, not per source.
	SourceEventID         string
	DeepLink              string
	CreatedByMembershipID memberid.ID
}

// CreateNotificationResult reports the new id and whether a row was actually
// written. Created=false is the idempotent no-op (the recipient already has
// this notice) or a muted category.
type CreateNotificationResult struct {
	NotificationID notification.ID
	Created        bool
}

// CreateNotificationHandler creates notifications.
type CreateNotificationHandler struct {
	repo  notification.Repository
	now   func() time.Time
	newID func() notification.ID
}

// NewCreateNotificationHandler wires the handler. newID is required
// (TestArch_HandlersInjectIDFactory); a nil now panics.
func NewCreateNotificationHandler(repo notification.Repository, now func() time.Time, newID func() notification.ID) CreateNotificationHandler {
	if newID == nil {
		panic("command: NewCreateNotificationHandler newID required")
	}
	if now == nil {
		panic("command: NewCreateNotificationHandler now required")
	}
	return CreateNotificationHandler{repo: repo, now: now, newID: newID}
}

// Handle creates the notification, treating a notice the recipient already has as success. A category the
// recipient muted writes nothing.
func (h CreateNotificationHandler) Handle(ctx context.Context, cmd CreateNotificationCommand) (CreateNotificationResult, error) {
	n, err := notification.New(notification.NewInput{
		ID:                    h.newID(),
		TenantID:              cmd.TenantID,
		RecipientMembershipID: cmd.RecipientMembershipID,
		Category:              cmd.Category,
		// The texts are composed from other records' names and comments, so an over-long one is cut.
		Title:                 textlimit.Cut(strings.TrimSpace(cmd.Title), notification.TitleMax, notification.TitleMax*utf8.UTFMax),
		Body:                  textlimit.Cut(strings.TrimSpace(cmd.Body), notification.BodyMax, notification.BodyMax*utf8.UTFMax),
		SourceModule:          cmd.SourceModule,
		SourceEntityType:      cmd.SourceEntityType,
		SourceEntityID:        cmd.SourceEntityID,
		SourceEventID:         cmd.SourceEventID,
		DeepLink:              cmd.DeepLink,
		CreatedByMembershipID: cmd.CreatedByMembershipID,
		Now:                   h.now(),
	})
	if err != nil {
		return CreateNotificationResult{}, fmt.Errorf("create notification: %w", err)
	}
	muted, err := h.repo.ListMuted(ctx, cmd.TenantID, cmd.RecipientMembershipID)
	if err != nil {
		return CreateNotificationResult{}, fmt.Errorf("create notification: %w", err)
	}
	if slices.Contains(muted, cmd.Category) {
		return CreateNotificationResult{NotificationID: n.ID()}, nil
	}
	if aerr := h.repo.Add(ctx, n); aerr != nil {
		if errors.Is(aerr, notification.ErrDuplicateNotice) {
			return CreateNotificationResult{NotificationID: n.ID(), Created: false}, nil
		}
		return CreateNotificationResult{}, fmt.Errorf("create notification: %w", aerr)
	}
	return CreateNotificationResult{NotificationID: n.ID(), Created: true}, nil
}
