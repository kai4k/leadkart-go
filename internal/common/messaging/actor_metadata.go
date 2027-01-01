package messaging

import (
	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/actclaim"
	"github.com/leadkart/leadkart-go/internal/common/actor"
)

// ActorFromMetadata restores, onto the message's context, who started the work the message belongs to: the
// person (HeaderActorID) and the RFC 8693 act claim of an operator impersonating a company
// (HeaderActOperatorID, HeaderActSessionID, HeaderActReason), and the request it belongs to
// (HeaderCorrelationID). The outbox stamped them on the message from
// its producer's context ([stampOutboxMetadata]), so a saga's later steps, which run on another module's
// subscriber, write their rows and their own outbox messages as the same person and under the same claim
// as the single transaction did (design X4E §7).
//
// A malformed person id restores no person. A claim is restored whole or not at all: an operator or session id
// that is present but malformed drops the claim (the audit feed and the outbox refuse a half claim), and a
// reason alone is no claim. A message that carries none leaves the context bare. It runs before the
// idempotency middleware on every handler, as a global router middleware.
func ActorFromMetadata() message.HandlerMiddleware {
	return func(h message.HandlerFunc) message.HandlerFunc {
		return func(msg *message.Message) ([]*message.Message, error) {
			ctx := msg.Context()
			if person := validUUIDHeader(msg, HeaderActorID); person != "" {
				ctx = actor.WithPerson(ctx, person)
			}
			if id := validUUIDHeader(msg, HeaderCorrelationID); id != "" {
				ctx = actor.WithCorrelation(ctx, id)
			}
			if claim, ok := actClaimOf(msg); ok {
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

// actClaimOf reads the act claim off msg: whole, or not at all.
func actClaimOf(msg *message.Message) (actclaim.Claim, bool) {
	claim := actclaim.Claim{Reason: msg.Metadata.Get(HeaderActReason)}
	for key, dst := range map[string]*string{HeaderActOperatorID: &claim.OperatorID, HeaderActSessionID: &claim.SessionID} {
		v := msg.Metadata.Get(key)
		if v == "" {
			continue
		}
		if _, err := uuid.Parse(v); err != nil {
			return actclaim.Claim{}, false
		}
		*dst = v
	}
	if claim.OperatorID == "" && claim.SessionID == "" {
		return actclaim.Claim{}, false // a reason alone is not a claim
	}
	return claim, true
}
