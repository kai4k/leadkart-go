package command

import (
	"context"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/imports/integrationevents"
)

// ClaimedKeys is the claimed-keys read model (design 2026-12-12 §4.2.3): the keys the records of each
// per-row kind carry, fed by the chunk events. It mirrors the records and is never their source of
// truth. Every method joins the transaction on ctx.
type ClaimedKeys interface {
	// AddMissing adds the claims' keys of kind with their records, leaving a key that is there as it
	// is (insert-if-absent: a redelivery or a race is no error).
	AddMissing(ctx context.Context, tenantID tenant.ID, kind bulkimport.Kind, claims []bulkimport.Claim) error

	// ListByKeys answers key → record id for those of keys that are claimed.
	ListByKeys(ctx context.Context, tenantID tenant.ID, kind bulkimport.Kind, keys []string) (map[string]string, error)
}

// OutboxEnqueuer writes imports integration events to the outbox, in the transaction on ctx.
type OutboxEnqueuer interface {
	EnqueueInTx(ctx context.Context, events ...integrationevents.Event) error
}
