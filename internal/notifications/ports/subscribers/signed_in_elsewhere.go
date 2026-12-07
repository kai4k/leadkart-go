package subscribers

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	identityevents "github.com/leadkart/leadkart-go/internal/identity/integrationevents"
	"github.com/leadkart/leadkart-go/internal/notifications/app/command"
	"github.com/leadkart/leadkart-go/internal/notifications/domain/notification"
)

// HandlerMemberSignedInElsewhere is the CI-stable handler name.
const HandlerMemberSignedInElsewhere = "notifications.subscribers.MemberSignedInElsewhere"

const (
	signedInElsewhereDeepLink = "/settings/users"
	// maxSignedInElsewhereNotice caps the members told in one company (the email-change cap).
	maxSignedInElsewhereNotice = 20
)

// arch-test:idempotency-via-dedup-window — each notice routes through CreateNotification →
// repository.Add, whose time-windowed dedup probe (recipient, category, source module/type/id) suppresses
// a re-delivered event (ErrDuplicateInDedupWindow → success); the source id is the person's membership in
// the company told and the session, so a redelivery of one sign-in is one row and each sign-in its own.

// SignedInElsewhereSubscriber tells a company that one of its people signed in to another company
// (owner decision 4, 2026-12-08): a person still current (Active or Inactive) in company Y who signs in
// to company X (a password sign-in, the company choice or a switch: every session start) is reported to
// Y's members who may mark them as left and to their Active manager there, so Y can mark them Left. It
// never names X (cross-company privacy). The notice opens the member in Team.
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
	got, err := h.resolver.SignedInElsewhere(ctx, evt.PersonID, tenant.ID(evt.SessionTenantID.String()))
	if err != nil {
		return fmt.Errorf("notifications signed-in-elsewhere: resolve: %w", err)
	}
	name := got.Name
	if name == "" {
		name = "A member"
	}
	for _, c := range got.Companies {
		for _, to := range c.Tell[:min(len(c.Tell), maxSignedInElsewhereNotice)] {
			if _, err := h.create.Handle(ctx, command.CreateNotificationCommand{
				TenantID:              c.TenantID,
				RecipientMembershipID: to,
				Category:              notification.CategoryMemberSignedInElsewhere,
				Title:                 "Signed in to another company",
				Body:                  name + " signed in to another company. If they have left, mark them as left.",
				SourceModule:          "identity",
				SourceEntityType:      SourceMemberSignedInElsewhere,
				SourceEntityID:        c.MembershipID.String() + ":" + evt.SessionID.String(),
				DeepLink:              signedInElsewhereDeepLink,
			}); err != nil {
				return fmt.Errorf("notifications signed-in-elsewhere: %w", err)
			}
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
