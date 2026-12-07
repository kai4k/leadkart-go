package subscribers

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	identityevents "github.com/leadkart/leadkart-go/internal/identity/integrationevents"
	"github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
)

// HandlerMembersImported is the CI-stable handler name.
const HandlerMembersImported = "notifications.subscribers.MembersImported"

const membersImportedDeepLink = "/settings/users"

// arch-test:idempotency-via-dedup-window — each notice routes through CreateNotification →
// repository.Add, whose time-windowed dedup probe (recipient, category, source module/type/id) suppresses
// a re-delivered event (ErrDuplicateInDedupWindow → success); the source id is the chunk id, which a
// retried commit does not change (the idempotency middleware replays the stored answer and emits nothing).

// MembersImportedSubscriber tells each existing manager how many people a Team import chunk put under
// them: one summary per manager and chunk, never one per person. The event names existing Active
// managers only (identity refuses a Left or ineligible manager and does not count an Inactive one),
// never the imported people, who are Inactive and cannot sign in. The author is the importing member; staff imports (ADR 0076) carry none, so the
// operator is never shown to the company.
type MembersImportedSubscriber struct {
	create command.CreateNotificationHandler
	log    *slog.Logger
}

// NewMembersImportedSubscriber wires the subscriber. log is required.
func NewMembersImportedSubscriber(create command.CreateNotificationHandler, log *slog.Logger) *MembersImportedSubscriber {
	if log == nil {
		panic("subscribers: NewMembersImportedSubscriber log required")
	}
	return &MembersImportedSubscriber{create: create, log: log}
}

// Handle is the typed cqrs handler for identity.members_imported.v1.
func (h *MembersImportedSubscriber) Handle(ctx context.Context, evt *identityevents.MembersImportedV1) error {
	for _, r := range evt.ManagerReports {
		if r.Count <= 0 {
			continue
		}
		if _, err := h.create.Handle(ctx, command.CreateNotificationCommand{
			TenantID:              tenant.ID(evt.TenantIDClaim.String()),
			RecipientMembershipID: membership.ID(r.ManagerMembershipID.String()),
			Category:              notification.CategoryMembersImported,
			Title:                 "New people in your team",
			Body:                  membersImportedBody(r.Count),
			SourceModule:          "identity",
			SourceEntityType:      SourceMembersImported,
			SourceEntityID:        evt.ChunkID.String(),
			DeepLink:              membersImportedDeepLink,
			CreatedByMembershipID: membership.ID(midString(evt.ActorMembershipID)),
		}); err != nil {
			return fmt.Errorf("notifications members-imported: %w", err)
		}
	}
	return nil
}

func membersImportedBody(n int) string {
	const tail = " imported to report to you. They can sign in once an admin activates them."
	if n == 1 {
		return "1 person was" + tail
	}
	return fmt.Sprintf("%d people were", n) + tail
}

// MembersImportedHandlers registers the import summary. Replay-safe: it says an import chunk landed, which
// does not un-happen; the dedup window keeps a double delivery to one row.
func MembersImportedHandlers(s *MembersImportedSubscriber) []cqrs.EventHandler {
	if s == nil {
		return nil
	}
	return []cqrs.EventHandler{messaging.ReplaySafe(cqrs.NewEventHandler(HandlerMembersImported, s.Handle))}
}
