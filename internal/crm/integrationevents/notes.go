package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// CrmLeadNoteAddedV1 — a note was written on a lead. One event per note, never an edit or a delete (notes
// are append-only). The body is not on the wire: a consumer reads the note through CRM.
//
// Wire alias: `crm.lead_note_added.v1`. Tenant-scoped.
type CrmLeadNoteAddedV1 struct {
	NoteID        uuid.UUID `json:"note_id"`
	LeadID        uuid.UUID `json:"lead_id"`
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	By            uuid.UUID `json:"by"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (CrmLeadNoteAddedV1) Topic() string { return "crm.lead_note_added.v1" }

// OccurredAt returns the domain timestamp.
func (e CrmLeadNoteAddedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e CrmLeadNoteAddedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = CrmLeadNoteAddedV1{}

	_ = register(CrmLeadNoteAddedV1{})
)
