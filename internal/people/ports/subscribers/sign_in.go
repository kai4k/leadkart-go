// Package subscribers holds People's inbound event subscribers.
package subscribers

import (
	"context"

	"github.com/ThreeDotsLabs/watermill/components/cqrs"
	"github.com/google/uuid"

	identityevents "github.com/leadkart/leadkart-go/internal/identity/integrationevents"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/people/app/command"
	"github.com/leadkart/leadkart-go/internal/people/domain/signin"
)

// HandlerSignInLog is the CI-stable handler name. DO NOT rename.
const HandlerSignInLog = "people.subscribers.SignInLog"

// arch-test:idempotency-via-natural-key — sign_ins is unique per session; a replay adds nothing.

// SignInSubscriber writes the sign-in log from identity.person_session_started.v1.
type SignInSubscriber struct{ record command.RecordSignInHandler }

// NewSignInSubscriber wires the subscriber.
func NewSignInSubscriber(record command.RecordSignInHandler) *SignInSubscriber {
	return &SignInSubscriber{record: record}
}

// Handlers answers the module's subscribers.
func Handlers(signIns *SignInSubscriber, registered *MembersRegisteredSubscriber) []cqrs.EventHandler {
	return []cqrs.EventHandler{
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerSignInLog, signIns.Handle)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerMembersRegistered, registered.Handle)),
	}
}

// Handle records a company session; a session of no company membership is not logged.
func (h *SignInSubscriber) Handle(ctx context.Context, evt *identityevents.PersonSessionStartedV1) error {
	if evt.SessionTenantID == uuid.Nil || evt.SessionMembershipID == uuid.Nil {
		return nil
	}
	return h.record.Handle(ctx, signin.SignIn{
		SessionID: evt.SessionID.String(), TenantID: tenancy.ID(evt.SessionTenantID.String()),
		Member: evt.SessionMembershipID.String(), At: evt.OccurredAtUTC,
	})
}
