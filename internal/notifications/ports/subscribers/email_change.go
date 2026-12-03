package subscribers

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	identityevents "github.com/leadkart/leadkart-go/internal/identity/integrationevents"
	"github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
)

// The CI-stable handler names.
const (
	HandlerEmailChanged        = "notifications.subscribers.EmailChanged"
	HandlerEmailChangeDenied   = "notifications.subscribers.EmailChangeDenied"
	emailChangeDeepLinkAccount = "/account"
)

// arch-test:idempotency-via-dedup-window — both handlers route through CreateNotification →
// repository.Add, whose time-windowed dedup probe (recipient, category, source type and id)
// suppresses a re-delivered event (ErrDuplicateInDedupWindow → success): the source id is the
// change (person and instant) or the denied request, so two different changes never merge.

// EmailChangeSubscriber tells a member about their sign-in email (ADR 0078). LeadKart sends no
// email, so the inbox is where the member learns that an admin changed their sign-in email or
// approved their request (identity.person_email_changed.v1, to the inbox the event names), or that
// their request was denied, with the reason (identity.email_change_request_denied.v1).
type EmailChangeSubscriber struct {
	create command.CreateNotificationHandler
	log    *slog.Logger
}

// NewEmailChangeSubscriber wires the subscriber. log is required.
func NewEmailChangeSubscriber(create command.CreateNotificationHandler, log *slog.Logger) *EmailChangeSubscriber {
	if log == nil {
		panic("subscribers: NewEmailChangeSubscriber log required")
	}
	return &EmailChangeSubscriber{create: create, log: log}
}

// HandleEmailChanged is the typed cqrs handler for identity.person_email_changed.v1. A change
// that names no inbox (nobody to tell) writes nothing.
func (h *EmailChangeSubscriber) HandleEmailChanged(ctx context.Context, evt *identityevents.PersonEmailChangedV1) error {
	if evt.NotifyTenantID == "" || evt.NotifyMembershipID == "" {
		return nil
	}
	body := "You now sign in with " + evt.NewEmail + ". Every device was signed out."
	if evt.RequestID != "" {
		body = "Your request was approved. " + body
	}
	_, err := h.create.Handle(ctx, command.CreateNotificationCommand{
		TenantID:              tenant.ID(evt.NotifyTenantID),
		RecipientMembershipID: membership.ID(evt.NotifyMembershipID),
		Category:              notification.CategoryEmailChange,
		Title:                 "Your sign-in email was changed",
		Body:                  body,
		SourceModule:          "identity",
		SourceEntityType:      SourceEmailChanged,
		SourceEntityID:        evt.PersonID.String() + ":" + evt.OccurredAtUTC.UTC().Format(time.RFC3339Nano),
		DeepLink:              emailChangeDeepLinkAccount,
	})
	if err != nil {
		return fmt.Errorf("notifications email-changed: %w", err)
	}
	return nil
}

// HandleDenied is the typed cqrs handler for identity.email_change_request_denied.v1.
func (h *EmailChangeSubscriber) HandleDenied(ctx context.Context, evt *identityevents.EmailChangeRequestDeniedV1) error {
	_, err := h.create.Handle(ctx, command.CreateNotificationCommand{
		TenantID:              tenant.ID(evt.TenantIDClaim.String()),
		RecipientMembershipID: membership.ID(evt.RequesterMembershipID.String()),
		Category:              notification.CategoryEmailChange,
		Title:                 "Your email change was not approved",
		Body:                  evt.Reason,
		SourceModule:          "identity",
		SourceEntityType:      SourceEmailChangeDenied,
		SourceEntityID:        evt.RequestID.String(),
		DeepLink:              emailChangeDeepLinkAccount,
		CreatedByMembershipID: membership.ID(midString(evt.DecidedByMembership)),
	})
	if err != nil {
		return fmt.Errorf("notifications email-change-denied: %w", err)
	}
	return nil
}
