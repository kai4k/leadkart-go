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
// "the work went elsewhere" and "the new approver", and may receive the work too).
const (
	sourceHandoverAdmin     = "member_handover_admin"
	sourceHandoverLead      = "member_handover_lead"
	sourceHandoverApprover  = "member_handover_approver"
	sourceHandoverReport    = "member_handover_report"
	sourceHandoverReceiver  = "member_handover_receiver_" // + the kind: leads, tasks
	handoverDeepLinkTeam    = "/settings/users"
	handoverDeepLinkLeads   = "/leads"
	handoverDeepLinkTasks   = "/tasks"
	handoverDeepLinkRequest = "/permission-requests"
)

// arch-test:idempotency-via-dedup-window — every digest routes through CreateNotification → repository.Add, whose
// time-windowed dedup probe (recipient, category, source module/type/id) suppresses a re-delivered event
// (ErrDuplicateInDedupWindow → success); each digest has its own source type, so none is merged with another.

// MemberHandoverSubscriber sends the digests of a finished handover (ADR 0077), one notice per recipient
// and kind of digest, never one per record: the admin who deactivated the member (what moved and what is
// left), each receiver of the work (per kind, with the count: the hand-over's leads carry no batch notice
// of their own, LVR-M9), the team lead (when work went to someone else or stayed in their custody), each
// report that moved (a new manager), and each new approver with their own count of the permission
// requests that waited on the leaver (LVR-I8): the reports' new manager for the moved reports, the team
// lead for the reports that stayed.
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

type handoverNotice struct{ to, source, title, body, link string }

// Handle is the typed cqrs handler for identity.member_handover_completed.v1.
func (h *MemberHandoverSubscriber) Handle(ctx context.Context, evt *identityevents.MemberHandoverCompletedV1) error {
	for _, n := range handoverNotices(evt) {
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

// handoverNotices are the digests of one finished hand-over.
func handoverNotices(evt *identityevents.MemberHandoverCompletedV1) []handoverNotice {
	who := evt.MemberName
	if who == "" {
		who = "A team member"
	}
	var out []handoverNotice
	add := func(to uuid.UUID, source, title, body, link string) {
		if to != uuid.Nil {
			out = append(out, handoverNotice{to.String(), source, title, body, link})
		}
	}
	add(evt.RequestedBy, sourceHandoverAdmin, who+"'s work is handed over", handoverAdminBody(evt), handoverDeepLinkTeam)
	for _, w := range evt.Work {
		if w.Assigned > 0 {
			were := "were"
			if w.Assigned == 1 {
				were = "was"
			}
			add(w.TargetMembershipID, sourceHandoverReceiver+w.Kind, fmt.Sprintf("You now hold %s that %s %s's", count(w.Assigned, w.Kind), were, who),
				"They were handed over when "+who+" left the company.", receiverLink(w.Kind, evt.HandoverID))
		}
	}
	left, away := handoverWork(evt)
	if away != "" || left != "" {
		add(evt.LeadMembershipID, sourceHandoverLead, who+"'s work", joinWords(away, left)+".", handoverDeepLinkLeads)
	}
	moved := min(evt.RequestsToNewManager, evt.RequestsWaiting)
	kept := evt.RequestsWaiting - moved
	if evt.ReportsTo == uuid.Nil || evt.ReportsTo == evt.LeadMembershipID {
		moved, kept = 0, evt.RequestsWaiting // one approver takes them all
	}
	approve := func(to uuid.UUID, n int) {
		if n > 0 {
			add(to, sourceHandoverApprover, "You approve what waited on "+who,
				fmt.Sprintf("%s that waited on %s now wait for you.", count(n, "permission requests"), who), handoverDeepLinkRequest)
		}
	}
	approve(evt.ReportsTo, moved)
	approve(evt.LeadMembershipID, kept)
	for _, report := range evt.MovedReports {
		add(report, sourceHandoverReport, "You have a new manager", who+" left the company. Your reporting line moved.", handoverDeepLinkTeam)
	}
	return out
}

// receiverLink is where the receiver finds what they now hold: the hand-over's book of leads, or tasks.
func receiverLink(kind string, handover uuid.UUID) string {
	if kind == "leads" {
		return handoverDeepLinkLeads + "?handover=" + handover.String()
	}
	return handoverDeepLinkTasks
}

// count is "1 lead", "3 leads": the kind is plural, a single one drops the s.
func count(n int, plural string) string {
	if n == 1 && len(plural) > 1 && plural[len(plural)-1] == 's' {
		return "1 " + plural[:len(plural)-1]
	}
	return fmt.Sprintf("%d %s", n, plural)
}

// handoverWork says, in words, what went to someone other than the team lead and what stayed behind.
func handoverWork(evt *identityevents.MemberHandoverCompletedV1) (left, away string) {
	for _, w := range evt.Work {
		if w.Assigned > 0 && w.TargetMembershipID != uuid.Nil && w.TargetMembershipID != evt.LeadMembershipID {
			away = joinWords(away, count(w.Assigned, w.Kind)+" went to another member")
		}
		if w.Remaining > 0 {
			left = joinWords(left, count(w.Remaining, w.Kind)+" still wait for you as team lead")
		}
	}
	return left, away
}

func handoverAdminBody(evt *identityevents.MemberHandoverCompletedV1) string {
	body := ""
	for _, w := range evt.Work {
		body = joinWords(body, count(w.Assigned, w.Kind)+" moved")
	}
	for _, w := range evt.Work {
		if w.Remaining > 0 {
			body = joinWords(body, count(w.Remaining, w.Kind)+" still wait for an owner")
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
