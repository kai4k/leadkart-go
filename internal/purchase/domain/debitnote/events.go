package debitnote

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Event is the sealed marker every debitnote domain event satisfies.
type Event interface{ isDebitNoteEvent() }

// One event per fact (design 2026-12-12 §4.6): each type names one thing that happened.

// Issued — a debit note was issued.
type Issued struct {
	NoteID     ID
	TenantID   tenant.ID
	SupplierID string
	At         time.Time
}

func (Issued) isDebitNoteEvent() {}

// CreditNoteRecorded — the supplier's credit-note number was recorded.
type CreditNoteRecorded struct {
	NoteID     ID
	TenantID   tenant.ID
	SupplierID string
	At         time.Time
}

func (CreditNoteRecorded) isDebitNoteEvent() {}
