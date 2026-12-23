package realtime

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
)

// NoopPusher is the zero-effect implementation. Wired into the worker
// composition root (the worker has no client connections to push to)
// + into test fixtures that don't exercise the real-time surface.
//
// Per Mat Ryer canon — no implicit fallback. Production HTTP host
// wires the concrete WebsocketPusher explicitly; NoopPusher is opt-in.
type NoopPusher struct{}

// Compile-time interface conformance.
var _ Pusher = NoopPusher{}

// PushToMembership is a no-op.
func (NoopPusher) PushToMembership(_ context.Context, _ tenancy.ID, _ memberid.ID, _ Envelope) {
}

// PushToTenant is a no-op.
func (NoopPusher) PushToTenant(_ context.Context, _ tenancy.ID, _ Envelope) {}
