package debitnote

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Event is the sealed marker every debitnote domain event satisfies.
type Event interface{ isDebitNoteEvent() }

// One event per fact (design 2026-12-12 §4.6): each type names one thing that happened.

// Return is the units a goods-return note sends back from one batch, summed per batch.
type Return struct {
	BatchID  string
	Quantity int64
}

// Recorded — a goods-return debit note was recorded Pending: Inventory is asked to send the quarantined units
// back to the maker. Also the request sent again by a resend.
type Recorded struct {
	NoteID     ID
	TenantID   tenant.ID
	NumberSeq  int64
	SupplierID string
	Returns    []Return
	RecordedBy membership.ID
	At         time.Time
}

func (Recorded) isDebitNoteEvent() {}

// Issued — a debit note was issued: at once for a short or rate-difference note, else when Inventory sent the
// goods back.
type Issued struct {
	NoteID     ID
	TenantID   tenant.ID
	SupplierID string
	At         time.Time
}

func (Issued) isDebitNoteEvent() {}

// Failed — a pending debit note failed: Inventory refused and nothing was sent back.
type Failed struct {
	NoteID      ID
	TenantID    tenant.ID
	NumberSeq   int64
	Failure     Failure
	RequestedBy membership.ID
	At          time.Time
}

func (Failed) isDebitNoteEvent() {}

// CreditNoteRecorded — the supplier's credit-note number was recorded.
type CreditNoteRecorded struct {
	NoteID     ID
	TenantID   tenant.ID
	SupplierID string
	At         time.Time
}

func (CreditNoteRecorded) isDebitNoteEvent() {}
