package messaging

import (
	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/actclaim"
	"github.com/leadkart/leadkart-go/internal/common/actor"
)

// ActorFromMetadata restores, onto the message's context, who started the work the message belongs to: the
// person (HeaderActorID) and the RFC 8693 act claim of an operator impersonating a company
// (HeaderActOperatorID, HeaderActSessionID, HeaderActReason). The outbox stamped them on the message from
// its producer's context ([stampOutboxMetadata]), so a saga's later steps, which run on another module's
// subscriber, write their rows and their own outbox messages as the same person and under the same claim
// as the single transaction did (design X4E §7).
//
// A malformed id is dropped, never half-restored (the audit feed and the outbox refuse it too); a message
// that carries none leaves the context bare. It runs before the idempotency middleware on every handler,
// as a global router middleware.
func ActorFromMetadata() message.HandlerMiddleware {
	return func(h message.HandlerFunc) message.HandlerFunc {
		return func(msg *message.Message) ([]*message.Message, error) {
			ctx := msg.Context()
			if person := validUUIDHeader(msg, HeaderActorID); person != "" {
				ctx = actor.WithPerson(ctx, person)
			}
			claim := actclaim.Claim{
				OperatorID: validUUIDHeader(msg, HeaderActOperatorID),
				SessionID:  validUUIDHeader(msg, HeaderActSessionID),
				Reason:     msg.Metadata.Get(HeaderActReason),
			}
			if claim.OperatorID == "" && claim.SessionID == "" {
				claim = actclaim.Claim{} // a reason alone is not a claim
			}
			if !claim.IsZero() {
				ctx = actclaim.WithContext(ctx, claim)
			}
			msg.SetContext(ctx)
			return h(msg)
		}
	}
}

// validUUIDHeader is the header's value when it is a UUID, else "".
func validUUIDHeader(msg *message.Message, key string) string {
	v := msg.Metadata.Get(key)
	if _, err := uuid.Parse(v); err != nil {
		return ""
	}
	return v
}
