package subscribers

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	identityevents "github.com/leadkart/leadkart-go/internal/identity/integrationevents"
	"github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
)

// HandlerMemberHandover is the CI-stable handler name.
const HandlerMemberHandover = "notifications.subscribers.MemberHandover"

// The source-entity types of the digests: one per kind of recipient, so the dedup window that keeps a
// redelivery to one notice never merges two different digests to the same person (the team lead is both
// "the work went elsewhere" and "the new approver").
const (
	sourceHandoverAdmin     = "member_handover_admin"
	sourceHandoverLead      = "member_handover_lead"
	sourceHandoverApprover  = "member_handover_approver"
	sourceHandoverReport    = "member_handover_report"
	handoverDeepLinkTeam    = "/settings/users"
	handoverDeepLinkLeads   = "/leads"
	handoverDeepLinkRequest = "/permission-requests"
)

// arch-test:idempotency-via-dedup-window — every digest routes through CreateNotification → repository.Add, whose
// time-windowed dedup probe (recipient, category, source module/type/id) suppresses a re-delivered event
// (ErrDuplicateInDedupWindow → success); each digest has its own source type, so none is merged with another.

// MemberHandoverSubscriber sends the digests of a finished handover (ADR 0077), one notice per recipient
// and kind of digest, never one per record: the admin who deactivated the member (what moved and what is
// left), the team lead (when work went to someone else or stayed in their custody), each report that
// moved (a new manager) and the new approver (permission requests that waited on the leaver). The
// receivers of the work already got their own batch notice from the CRM's lead-assigned events.
type MemberHandoverSubscriber struct {
	create command.CreateNotificationHandler
	log    *slog.Logger
}

// NewMemberHandoverSubscriber wires the subscriber. log is required.
func NewMemberHandoverSubscriber(create command.CreateNotificationHandler, log *slog.Logger) *MemberHandoverSubscriber {
	if log == nil {
		panic("subscribers: NewMemberHandoverSubscriber log required")
	}
	return &MemberHandoverSubscriber{create: create, log: log}
}

// Handle is the typed cqrs handler for identity.member_handover_completed.v1.
func (h *MemberHandoverSubscriber) Handle(ctx context.Context, evt *identityevents.MemberHandoverCompletedV1) error {
	who := evt.MemberName
	if who == "" {
		who = "A team member"
	}
	left, away := handoverWork(evt)
	notices := []struct {
		to, source, title, body, link string
	}{}
	add := func(to uuid.UUID, source, title, body, link string) {
		if to != uuid.Nil {
			notices = append(notices, struct{ to, source, title, body, link string }{to.String(), source, title, body, link})
		}
	}
	add(evt.RequestedBy, sourceHandoverAdmin, who+"'s work is handed over", handoverAdminBody(evt), handoverDeepLinkTeam)
	if away != "" || left != "" {
		add(evt.LeadMembershipID, sourceHandoverLead, who+"'s work", joinWords(away, left)+".", handoverDeepLinkLeads)
	}
	if evt.RequestsWaiting > 0 {
		add(evt.LeadMembershipID, sourceHandoverApprover, "You approve what waited on "+who,
			fmt.Sprintf("%d permission request(s) that waited on %s now wait for you.", evt.RequestsWaiting, who), handoverDeepLinkRequest)
	}
	for _, report := range evt.MovedReports {
		add(report, sourceHandoverReport, "You have a new manager", who+" left the company. Your reporting line moved.", handoverDeepLinkTeam)
	}
	for _, n := range notices {
		if _, err := h.create.Handle(ctx, command.CreateNotificationCommand{
			TenantID:              tenant.ID(evt.TenantIDClaim.String()),
			RecipientMembershipID: membership.ID(n.to),
			Category:              notification.CategoryMemberHandover,
			Title:                 n.title,
			Body:                  n.body,
			SourceModule:          "identity",
			SourceEntityType:      n.source,
			SourceEntityID:        evt.HandoverID.String(),
			DeepLink:              n.link,
			CreatedByMembershipID: membership.ID(midString(evt.RequestedBy)),
		}); err != nil {
			return fmt.Errorf("notifications member-handover (%s): %w", n.source, err)
		}
	}
	return nil
}

// handoverWork says, in words, what went to someone other than the team lead and what stayed behind.
func handoverWork(evt *identityevents.MemberHandoverCompletedV1) (left, away string) {
	for _, w := range evt.Work {
		if w.Assigned > 0 && w.TargetMembershipID != uuid.Nil && w.TargetMembershipID != evt.LeadMembershipID {
			away = joinWords(away, fmt.Sprintf("%d %s went to another member", w.Assigned, w.Kind))
		}
		if w.Remaining > 0 {
			left = joinWords(left, fmt.Sprintf("%d %s still wait for you as team lead", w.Remaining, w.Kind))
		}
	}
	return left, away
}

func handoverAdminBody(evt *identityevents.MemberHandoverCompletedV1) string {
	body := ""
	for _, w := range evt.Work {
		body = joinWords(body, fmt.Sprintf("%d %s moved", w.Assigned, w.Kind))
	}
	for _, w := range evt.Work {
		if w.Remaining > 0 {
			body = joinWords(body, fmt.Sprintf("%d %s still wait for an owner", w.Remaining, w.Kind))
		}
	}
	return body + "."
}

func joinWords(a, b string) string {
	if a == "" {
		return b
	}
	return a + "; " + b
}
