// wire_dispatch.go — the worker side of the Dispatch module (ADR 0063, BRD §6.6, design X4E §2).
package main

import (
	"github.com/leadkart/leadkart-go/internal/common/messaging"
	dispatchadapters "github.com/leadkart/leadkart-go/internal/dispatch/adapters"
	dispatchservice "github.com/leadkart/leadkart-go/internal/dispatch/service"
)

// wireDispatch wires Dispatch's subscribers. Consumes the Orders `orders.order_packed.v1` event → mint
// a pending ConsignmentNote slot (or refresh it for a newer pack); `orders.order_cancelled.v1` → fail the
// consignment (compensation); `orders.order_reopened.v1` → withdraw a packed order's note (apply credit plan 2
// T8); and, as the initiator of the dispatch saga, `orders.order_dispatched.v1` / `orders.order_dispatch_refused.v1`
// → the note ends dispatched or dispatch_failed.
func wireDispatch(deps hostDeps) moduleWiring {
	pool, tx := deps.Pool, deps.Tx
	return moduleWiring{
		handlers: dispatchservice.NewEventHandlers(pool, tx, deps.Log),
		// The dispatch saga (design X4E §2): a note dispatching past the stall bound.
		stalls: map[string]messaging.StallCounter{
			"dispatch.consignment_note": dispatchadapters.NewSagaStallPG(pool, tx).CountStalledDispatches,
		},
	}
}
