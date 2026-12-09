package subscribers

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	identityevents "github.com/leadkart/leadkart-go/internal/identity/integrationevents"
	"github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
)

// HandlerMemberSignedInElsewhere is the CI-stable handler name.
const HandlerMemberSignedInElsewhere = "notifications.subscribers.MemberSignedInElsewhere"

const (
	signedInElsewhereDeepLink = "/settings/users"
	// maxSignedInElsewhereNotice caps the members told (the email-change cap).
	maxSignedInElsewhereNotice = 20
)

// arch-test:idempotency-via-dedup-window — each notice routes through CreateNotification →
// repository.Add, whose time-windowed dedup probe (recipient, category, source module/type/id) suppresses
// a re-delivered event (ErrDuplicateInDedupWindow → success); the source id is the member's membership and
// the session, so a redelivery of one sign-in is one row and each sign-in its own.

// SignedInElsewhereSubscriber tells a company that one of its members signed in on another device
// (one device per login, ADR 0079 amendment fix round 1, I1): a session start that ended the same
// login's earlier session (a password sign-in, the company choice or a switch onto that login) is
// reported to that company's members who may switch off or mark the member as left and to their Active
// manager there. A first session of a login ends nothing and tells nobody; no other company is told
// (a person's logins in other companies keep their sessions). The notice opens the member in Team.
type SignedInElsewhereSubscriber struct {
	create   command.CreateNotificationHandler
	resolver command.SignedInElsewhereResolver
	log      *slog.Logger
}

// NewSignedInElsewhereSubscriber wires the subscriber. resolver and log are required.
func NewSignedInElsewhereSubscriber(create command.CreateNotificationHandler, resolver command.SignedInElsewhereResolver, log *slog.Logger) *SignedInElsewhereSubscriber {
	if resolver == nil || log == nil {
		panic("subscribers: NewSignedInElsewhereSubscriber resolver and log required")
	}
	return &SignedInElsewhereSubscriber{create: create, resolver: resolver, log: log}
}

// Handle is the typed cqrs handler for identity.person_session_started.v1.
func (h *SignedInElsewhereSubscriber) Handle(ctx context.Context, evt *identityevents.PersonSessionStartedV1) error {
	if evt.PreviousSessionID == uuid.Nil {
		return nil
	}
	in, member := tenant.ID(evt.SessionTenantID.String()), membership.ID(evt.SessionMembershipID.String())
	got, err := h.resolver.SignedInElsewhere(ctx, evt.PersonID, in, member)
	if err != nil {
		return fmt.Errorf("notifications signed-in-elsewhere: resolve: %w", err)
	}
	name := got.Name
	if name == "" {
		name = "A member"
	}
	for _, to := range got.Tell[:min(len(got.Tell), maxSignedInElsewhereNotice)] {
		if _, err := h.create.Handle(ctx, command.CreateNotificationCommand{
			TenantID:              in,
			RecipientMembershipID: to,
			Category:              notification.CategoryMemberSignedInElsewhere,
			Title:                 "Signed in on another device",
			Body:                  name + " signed in on another device, and the earlier session ended.",
			SourceModule:          "identity",
			SourceEntityType:      SourceMemberSignedInElsewhere,
			SourceEntityID:        member.String() + ":" + evt.SessionID.String(),
			DeepLink:              signedInElsewhereDeepLink,
		}); err != nil {
			return fmt.Errorf("notifications signed-in-elsewhere: %w", err)
		}
	}
	return nil
}

// SignedInElsewhereHandlers registers the notice. Replay-safe: it says a sign-in happened, which does not
// un-happen, and the resolver reads who is still current at delivery (a member marked Left since is not
// reported); the dedup window keeps a double delivery to one row.
func SignedInElsewhereHandlers(s *SignedInElsewhereSubscriber) []cqrs.EventHandler {
	if s == nil {
		return nil
	}
	return []cqrs.EventHandler{messaging.ReplaySafe(cqrs.NewEventHandler(HandlerMemberSignedInElsewhere, s.Handle))}
}
