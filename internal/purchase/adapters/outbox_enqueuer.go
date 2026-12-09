package adapters

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/purchase/integrationevents"
)

// OutboxEnqueuer writes the Purchase events no aggregate carries (an import chunk's) to the outbox, in
// the caller's transaction (ADR 0064/0067). Stateless.
type OutboxEnqueuer struct{}

// NewOutboxEnqueuer returns a stateless enqueuer.
func NewOutboxEnqueuer() *OutboxEnqueuer { return &OutboxEnqueuer{} }

// ErrNoActiveTx is returned when EnqueueInTx runs outside a transaction (a programmer bug): an event
// written apart from the chunk's records would outlive their rollback.
var ErrNoActiveTx = errors.New("purchase outbox: no active tx in ctx (call from the chunk's transaction)")

// EnqueueInTx writes the events to the outbox in the transaction on ctx; every Purchase event is
// tenant-scoped, and the first names the tenant the outbox stamps.
func (e *OutboxEnqueuer) EnqueueInTx(ctx context.Context, events ...integrationevents.Event) error {
	if len(events) == 0 {
		return nil
	}
	tx, ok := pg.TxFromContext(ctx)
	if !ok {
		return ErrNoActiveTx
	}
	tid := uuid.Nil
	if ts, ok := events[0].(integrationevents.TenantScoped); ok {
		tid = ts.TenantID()
	}
	return messaging.PublishOutbox(ctx, tx, integrationevents.Topic, tid, events)
}
