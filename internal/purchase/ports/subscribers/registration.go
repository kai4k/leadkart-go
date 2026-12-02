package subscribers

import (
	"github.com/ThreeDotsLabs/watermill/components/cqrs"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
)

// arch-test:idempotency-via-router-middleware — the cqrs handlers built here are registered via
// messaging.Router.AddCqrsHandler, which attaches IdempotencyMiddleware to every handler; per-handler
// idempotency strategy is documented at each subscriber.

// Handlers returns the Purchase cqrs handlers. A nil subscriber (a test fixture that opts out) is
// skipped. The EventProcessor derives each handler's topic from the event alias
// (companysettings.policy_changed.v1 → companysettings.events), so this takes no topic strings.
func Handlers(policyChanged *PolicyChangedSubscriber) []cqrs.EventHandler {
	if policyChanged == nil {
		return nil
	}
	// Replay-safe: the replica stores a policy only when its version is newer than the stored one, so a
	// late delivery is a no-op or an improvement, never a step back.
	return []cqrs.EventHandler{
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerPolicyChanged, policyChanged.Handle)),
		messaging.ReplaySafe(cqrs.NewEventHandler(HandlerPolicyRepublished, policyChanged.HandleRepublished)),
	}
}
