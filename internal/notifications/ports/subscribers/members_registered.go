package subscribers

import (
	"context"
	"fmt"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	identityevents "github.com/leadkart/leadkart-go/internal/identity/integrationevents"
	"github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
)

// HandlerMembersRegistered is the CI-stable handler name.
const HandlerMembersRegistered = "notifications.subscribers.MembersRegistered"

const membersRegisteredDeepLink = "/settings/users"

// arch-test:idempotency-via-dedup-window — each notice routes through CreateNotification →
// repository.Add, whose time-windowed dedup probe (recipient, category, source module/type/id) suppresses
// a re-delivered event (ErrDuplicateInDedupWindow → success); the source id is the manager's first new
// report in the event, which a redelivery does not change.

// MembersRegisteredSubscriber tells each manager how many people were added to report to them: one
// summary per manager and event, never one per person, on both paths (a manual add and a team import
// chunk, owner decision D4). Only a manager who was Active at registration is told (the event's
// ReportsToActive fact, never the manager's status now). A manager who added their own report
// is not told of it (the event names who made the members). The notice still has no author: the importer,
// or the operator of a staff import (ADR 0076), is never shown as its source.
type MembersRegisteredSubscriber struct {
	create command.CreateNotificationHandler
}

// NewMembersRegisteredSubscriber wires the subscriber.
func NewMembersRegisteredSubscriber(create command.CreateNotificationHandler) *MembersRegisteredSubscriber {
	return &MembersRegisteredSubscriber{create: create}
}

// Handle is the typed cqrs handler for identity.members_registered.v1.
func (h *MembersRegisteredSubscriber) Handle(ctx context.Context, evt *identityevents.MembersRegisteredV1) error {
	type reports struct {
		count int
		first uuid.UUID
	}
	byManager := map[uuid.UUID]*reports{}
	var order []uuid.UUID // the first-seen order, so the notices are written deterministically
	for _, it := range evt.Items {
		// A manager who added their own report knows (M-2); the actor is zero on a system path, so nobody matches.
		if it.ReportsTo == uuid.Nil || !it.ReportsToActive || it.ReportsTo == evt.CreatedByMembershipID {
			continue
		}
		r, ok := byManager[it.ReportsTo]
		if !ok {
			r = &reports{first: it.MembershipID}
			byManager[it.ReportsTo] = r
			order = append(order, it.ReportsTo)
		}
		r.count++
	}
	for _, manager := range order {
		r := byManager[manager]
		if _, err := h.create.Handle(ctx, command.CreateNotificationCommand{
			TenantID:              tenant.ID(evt.TenantIDClaim.String()),
			RecipientMembershipID: membership.ID(manager.String()),
			Category:              notification.CategoryMembersAdded,
			Title:                 "New people in your team",
			Body:                  membersRegisteredBody(evt.Source, r.count),
			SourceModule:          "identity",
			SourceEntityType:      SourceMembersAdded,
			SourceEntityID:        r.first.String(),
			DeepLink:              membersRegisteredDeepLink,
		}); err != nil {
			return fmt.Errorf("notifications members-registered: %w", err)
		}
	}
	return nil
}

// membersRegisteredBody words the notice by how the members came to be (ADR 0083 keeps the import body):
// an import creates them Inactive, so the manager is told they cannot sign in until an admin activates
// them; a manual add creates an Active member, who can sign in at once. The event carries no per-member
// status, so the source is the fact the wording follows.
func membersRegisteredBody(source string, n int) string {
	if source == string(membership.SourceImport) {
		const tail = " imported to report to you. They can sign in once an admin activates them."
		if n == 1 {
			return "1 person was" + tail
		}
		return fmt.Sprintf("%d people were", n) + tail
	}
	if n == 1 {
		return "1 person was added to report to you."
	}
	return fmt.Sprintf("%d people were added to report to you.", n)
}

// MembersRegisteredHandlers registers the summary. Replay-safe: it says people joined, which does not
// un-happen; the dedup window keeps a double delivery to one row.
func MembersRegisteredHandlers(s *MembersRegisteredSubscriber) []cqrs.EventHandler {
	if s == nil {
		return nil
	}
	return []cqrs.EventHandler{messaging.ReplaySafe(cqrs.NewEventHandler(HandlerMembersRegistered, s.Handle))}
}
