package adapters

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/integrationevents"
)

// OutboxEnqueuer writes integration events no aggregate carries (MemberHandoverCompletedV1) to the
// shared transactional outbox, under the active UoW tx from ctx. Stateless: the tx travels via ctx.
type OutboxEnqueuer struct{}

// NewOutboxEnqueuer returns a stateless enqueuer.
func NewOutboxEnqueuer() *OutboxEnqueuer { return &OutboxEnqueuer{} }

// ErrNoActiveTx is returned when EnqueueInTx runs outside a UoW.WithinTx closure (programmer bug).
var ErrNoActiveTx = errors.New("identity outbox: no active tx in ctx (call from UoW.WithinTx)")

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
	return writeOutboxEvents(ctx, tx, tid, events)
}
