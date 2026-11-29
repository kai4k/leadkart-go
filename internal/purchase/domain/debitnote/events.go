package debitnote

import (
	"context"
	"errors"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Event is the sealed marker every debit-note domain event satisfies.
type Event interface{ isDebitNoteEvent() }

// The actions a [ChangedEvent] names.
const (
	ActionIssued             = "issued"
	ActionCreditNoteRecorded = "credit_note_recorded"
)

// ChangedEvent fires when a debit note is issued and when the supplier's credit-note number is recorded.
type ChangedEvent struct {
	NoteID     ID
	TenantID   tenant.ID
	SupplierID string
	Action     string
	At         time.Time
}

func (ChangedEvent) isDebitNoteEvent() {}

// ErrNotFound — no debit note for the (tenant, id) pair (404).
var ErrNotFound = errors.New("debitnote: not found")

// Repository persists [DebitNote] aggregates.
type Repository interface {
	// Add persists a new note and drains its events.
	Add(ctx context.Context, d *DebitNote) error

	// GetByID returns the note or [ErrNotFound].
	GetByID(ctx context.Context, tenantID tenant.ID, id ID) (*DebitNote, error)

	// UpdateByID row-locks the note, runs mutator, persists and drains events when it returns
	// (true, nil); (false, nil) is a no-op; an error rolls back. Joins a surrounding transaction.
	UpdateByID(ctx context.Context, tenantID tenant.ID, id ID, mutator func(*DebitNote) (bool, error)) error
}
