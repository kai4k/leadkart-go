package adapters

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgconv"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// The list readers' parameter builders, for the routing test (every filter field binds) and the plan
// gates (the shipped statements planned with the values the readers bind).
var (
	ListPageParams        = listPageParams
	ReceivablesPageParams = receivablesPageParams
)

// PipelineQueueStates are the states the Home's queues read, for the test that holds them to HomeQueues' literal.
func PipelineQueueStates() []string {
	out := make([]string, 0, len(pipelineQueueStates))
	for _, s := range pipelineQueueStates {
		out = append(out, s.String())
	}
	return out
}

// RefreshReceivable runs the invoice receivable's recompute in the transaction on ctx, as a money writer does, for the
// money-lock tests.
func RefreshReceivable(ctx context.Context, tenantID, orderID string) error {
	tid, oid, err := tenantAndID(tenant.ID(tenantID), orderID)
	if err != nil {
		return err
	}
	tx, ok := pg.TxFromContext(ctx)
	if !ok {
		return ErrNoTx
	}
	return refreshReceivable(ctx, tx, tid, oid)
}

// RefreshOpeningReceivables runs the opening receivables' recompute in the transaction on ctx (its writer arrives with
// the applications, plan 2 Task 5), for the money-lock tests.
func RefreshOpeningReceivables(ctx context.Context, tenantID string, ids ...string) error {
	tid, err := pgconv.ParseUUID("tenant id", tenantID)
	if err != nil {
		return err
	}
	list, err := pgconv.ParseUUIDs("opening receivable id", ids)
	if err != nil {
		return err
	}
	tx, ok := pg.TxFromContext(ctx)
	if !ok {
		return ErrNoTx
	}
	return refreshOpeningReceivables(ctx, tx, tid, list)
}

// WalksPerCustomer is the receipts list's switch between the walk per customer and the company's walk (the scope a residual)
// for a rep's scope of n customers.
var WalksPerCustomer = walksPerCustomer
