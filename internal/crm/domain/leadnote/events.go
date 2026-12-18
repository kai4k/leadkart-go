package leadnote

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Event is the sealed marker of LeadNote domain events.
type Event interface{ isLeadNoteEvent() }

// AddedEvent fires once when a note is written; the repository maps it to crm.lead_note_added.v1.
type AddedEvent struct {
	NoteID   ID
	LeadID   crmlead.ID
	TenantID tenant.ID
	By       string
	At       time.Time
}

func (AddedEvent) isLeadNoteEvent() {}
