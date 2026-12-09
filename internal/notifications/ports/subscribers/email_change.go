package subscribers

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	identityevents "github.com/leadkart/leadkart-go/internal/identity/integrationevents"
	"github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
)

// The CI-stable handler names.
const (
	HandlerEmailChanged          = "notifications.subscribers.EmailChanged"
	HandlerEmailChangeDenied     = "notifications.subscribers.EmailChangeDenied"
	HandlerEmailChangeRequested  = "notifications.subscribers.EmailChangeRequested"
	HandlerEmailChangeRerouted   = "notifications.subscribers.EmailChangeRerouted"
	emailChangeDeepLinkAccount   = "/account"
	emailChangeDeepLinkCompany   = "/approvals/queue/email-changes/"
	emailChangeDeepLinkStaff     = "/operator/email-change-requests/"
	emailChangeApproverPlatform  = "platform"
	maxEmailChangeApproverNotice = 20
)

// arch-test:idempotency-via-dedup-window — every handler routes through CreateNotification →
// repository.Add, whose time-windowed dedup probe (recipient, category, source type and id)
// suppresses a re-delivered event (ErrDuplicateInDedupWindow → success): the source id is the
// change (person and instant) or the request, so two different changes never merge.

// EmailChangeSubscriber tells people about sign-in emails (ADR 0078). LeadKart sends no email,
// so the inbox is where a member learns that an admin changed their sign-in email or approved
// their request (identity.person_email_changed.v1, to the inbox the event names), or that their
// request was denied, with the reason (identity.email_change_request_denied.v1); and where the
// people who may decide a new request learn that it waits (identity.email_change_requested.v1).
type EmailChangeSubscriber struct {
	create    command.CreateNotificationHandler
	approvers command.EmailChangeApproverResolver
	log       *slog.Logger
}

// NewEmailChangeSubscriber wires the subscriber. approvers and log are required.
func NewEmailChangeSubscriber(create command.CreateNotificationHandler, approvers command.EmailChangeApproverResolver, log *slog.Logger) *EmailChangeSubscriber {
	if approvers == nil || log == nil {
		panic("subscribers: NewEmailChangeSubscriber approvers and log required")
	}
	return &EmailChangeSubscriber{create: create, approvers: approvers, log: log}
}

// HandleRequested is the typed cqrs handler for identity.email_change_requested.v1 (review
// ACR-I4): everyone who may decide the request is told it waits, the company's administrators
// who outrank the requester, or LeadKart staff for a request that is theirs (at most
// [maxEmailChangeApproverNotice]). A request nobody may decide is logged and acknowledged:
// retrying cannot make an approver appear.
func (h *EmailChangeSubscriber) HandleRequested(ctx context.Context, evt *identityevents.EmailChangeRequestedV1) error {
	return h.tellApprovers(ctx, approverNotice{tenantID: evt.TenantIDClaim, requester: evt.RequesterMembershipID, requestID: evt.RequestID,
		approver: evt.Approver, rank: evt.RequesterRank})
}

// HandleRerouted is the typed cqrs handler for identity.email_change_request_rerouted.v1
// (re-review 2 RR2-M5): a company request whose requester came to hold a rank only staff decide
// is now staff's, and staff are told it waits exactly as for a request that was theirs from the
// start (the same notice, so a redelivery is the same notice too).
func (h *EmailChangeSubscriber) HandleRerouted(ctx context.Context, evt *identityevents.EmailChangeRequestReroutedV1) error {
	return h.tellApprovers(ctx, approverNotice{tenantID: evt.TenantIDClaim, requester: evt.RequesterMembershipID, requestID: evt.RequestID,
		approver: emailChangeApproverPlatform})
}

// approverNotice is what telling a request's deciders needs.
type approverNotice struct {
	tenantID, requester, requestID uuid.UUID
	approver                       string
	rank                           int
}

// tellApprovers tells everyone who may decide the request that it waits.
func (h *EmailChangeSubscriber) tellApprovers(ctx context.Context, n approverNotice) error {
	inbox, link, kind := tenant.ID(n.tenantID.String()), emailChangeDeepLinkCompany, SourceEmailChangeRequested
	var to []membership.ID
	var err error
	if n.approver == emailChangeApproverPlatform {
		link, kind = emailChangeDeepLinkStaff, SourceStaffEmailChangeRequested
		inbox, to, err = h.approvers.StaffEmailChangeApprovers(ctx, inbox, membership.ID(n.requester.String()))
	} else {
		to, err = h.approvers.CompanyEmailChangeApprovers(ctx, inbox, membership.ID(n.requester.String()), n.rank)
	}
	if err != nil {
		return fmt.Errorf("notifications email-change-requested: approvers: %w", err)
	}
	if len(to) == 0 {
		h.log.WarnContext(ctx, "notifications: an email-change request has nobody who may decide it",
			"tenant_id", n.tenantID.String(), "request_id", n.requestID.String(), "approver", n.approver)
		return nil
	}
	for _, m := range to[:min(len(to), maxEmailChangeApproverNotice)] {
		_, err := h.create.Handle(ctx, command.CreateNotificationCommand{
			TenantID: inbox, RecipientMembershipID: m,
			Category:         notification.CategoryApprovalRequested,
			Title:            "Approval needed: a sign-in email change",
			Body:             "A member asks to change the email they sign in with. Open it to approve or deny.",
			SourceModule:     "identity",
			SourceEntityType: kind,
			SourceEntityID:   n.requestID.String(),
			DeepLink:         link + n.requestID.String(),
		})
		if err != nil {
			return fmt.Errorf("notifications email-change-requested: %w", err)
		}
	}
	return nil
}

// HandleEmailChanged is the typed cqrs handler for identity.person_email_changed.v1. A change
// that names no inbox (nobody to tell) writes nothing.
func (h *EmailChangeSubscriber) HandleEmailChanged(ctx context.Context, evt *identityevents.PersonEmailChangedV1) error {
	if evt.NotifyTenantID == "" || evt.NotifyMembershipID == "" {
		return nil
	}
	body := "You now sign in with " + evt.NewEmail + ". Every device was signed out."
	if evt.MovedToPersonID != uuid.Nil {
		// A company's change (ADR 0079 amendment): only this company's membership moved, and only
		// its sessions ended; the member's other companies are untouched.
		body = "You now sign in to this company with " + evt.NewEmail + ". You were signed out of this company."
	}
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
