package adapters

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/messaging"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/imports/app/command"
	"github.com/leadkart/leadkart-go/internal/imports/integrationevents"
)

// OutboxEnqueuer writes the imports integration events (imports.held_rows_released.v1) to the shared
// transactional outbox, under the active transaction from ctx. Stateless: the transaction travels via
// ctx.
type OutboxEnqueuer struct{}

// NewOutboxEnqueuer returns a stateless enqueuer.
func NewOutboxEnqueuer() *OutboxEnqueuer { return &OutboxEnqueuer{} }

var _ command.OutboxEnqueuer = (*OutboxEnqueuer)(nil)

// ErrNoActiveTx is returned when EnqueueInTx runs outside a unit of work (a programmer bug).
var ErrNoActiveTx = errors.New("imports outbox: no active tx in ctx (call from a tenant unit of work)")

// EnqueueInTx writes the events to the outbox in the caller's transaction.
func (e *OutboxEnqueuer) EnqueueInTx(ctx context.Context, events ...integrationevents.Event) error {
	if len(events) == 0 {
		return nil
	}
	tx, ok := pg.TxFromContext(ctx)
	if !ok {
		return ErrNoActiveTx
	}
	tid := uuid.Nil
	for _, ev := range events {
		if ts, ok := ev.(integrationevents.TenantScoped); ok {
			tid = ts.TenantID()
			break
		}
	}
	return messaging.PublishOutbox(ctx, tx, integrationevents.Topic, tid, events)
}
