package command

import (
	"context"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/integrationevents"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// TeamReader answers who is under a member in the reporting tree: the one read of
// Identity's reporting tree a lead scope needs (common/leadscope, ADR 0075). The composition
// root binds it to identity/adapters ReportingTreePG.
type TeamReader interface {
	// Subtree returns the member and everyone under them, any depth, left or not.
	Subtree(ctx context.Context, tenantID tenancy.ID, membershipID string) ([]hierarchy.Node, error)
}

// HeldRowReader reads a row the Import inbox holds, for a retry (design 2026-12-12 §4.2.3). The
// composition root binds it to the imports module's held-row query. It answers
// [bulkimport.ErrHeldRowNotFound] only for a row the inbox does not hold; an unbound or failing reader
// answers any other error, so a retry route answers 500 and a release is redelivered, never skipped.
type HeldRowReader interface {
	HeldRow(ctx context.Context, tenantID tenant.ID, rowID uuid.UUID) (bulkimport.HeldRowView, error)
}

// ImportEventEnqueuer writes the chunk events no aggregate carries to the outbox, in the transaction
// on ctx (adapters.OutboxEnqueuer).
type ImportEventEnqueuer interface {
	EnqueueInTx(ctx context.Context, events ...integrationevents.Event) error
}
