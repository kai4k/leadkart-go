package debitnote

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Event is the sealed marker every debit-note domain event satisfies.
type Event interface{ isDebitNoteEvent() }

// The actions a [ChangedEvent] names.
const (
	ActionIssued             = "issued"
	ActionCreditNoteRecorded = "credit_note_recorded" //nolint:gosec // G101 false positive: an event action name, not a credential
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
