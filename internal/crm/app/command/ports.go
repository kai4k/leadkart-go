package command

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
	"github.com/leadkart/leadkart-go/internal/common/hierarchy"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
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

// LeadProjection keeps the two columns a lead's list sorts by (migration 20261221010002): when the lead
// was last called and its next follow-up. Both are projections of events CRM raised itself, written only
// by their own statements, never by the lead aggregate; each is idempotent under replay (a time that only
// moves forward, a value recomputed from state).
type LeadProjection interface {
	// SetLastContacted records a call logged at loggedAt: the column only moves forward.
	SetLastContacted(ctx context.Context, tenantID tenant.ID, leadID crmlead.ID, loggedAt time.Time) error
	// RecomputeNextFollowUp sets the lead's next follow-up to the earliest due time of its pending
	// reminders, NULL when it has none.
	RecomputeNextFollowUp(ctx context.Context, tenantID tenant.ID, leadID crmlead.ID) error
}

// ReminderLeadOwnerProjector keeps the owner of a lead on the lead's pending reminders (the follow-ups worklist's read
// model): a projection written by its own statement, never by the reminder aggregate.
type ReminderLeadOwnerProjector interface {
	// ProjectLeadOwner sets, for the lead's pending reminders, the lead's current owner read now (NULL = the pool).
	ProjectLeadOwner(ctx context.Context, tenantID tenant.ID, leadID crmlead.ID) error
}

// PendingStep is the next step an imported lead's workbook row named, waiting on the lead for its import
// event to be taken in: the note, and the date of the next follow-up. Owner is the lead's owner now ("" for
// nobody yet), Importer the member who imported it ("" for LeadKart staff).
type PendingStep struct {
	LeadID     string
	Owner      string
	Importer   string
	Stage      string
	ImportID   uuid.UUID
	SourceKey  string
	Note       string
	FollowUpAt time.Time
}

// ImportStepStore reads and forgets the next steps of imported leads (the CRM lead repository).
type ImportStepStore interface {
	// PendingSteps are the leads among ids that still carry a next step.
	PendingSteps(ctx context.Context, tenantID tenant.ID, ids []string) ([]PendingStep, error)
	// ClearStep makes the lead forget its next step (idempotent).
	ClearStep(ctx context.Context, tenantID tenant.ID, leadID string) error
}
