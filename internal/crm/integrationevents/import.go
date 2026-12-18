package integrationevents

import (
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
)

// CustomersImportedV1 — one committed chunk of a customers import (workbook importer, ADR 0081), or
// one retry from the Import inbox (ChunkFacts.Retry): the leads it created, complete or incomplete,
// in the chunk's row order. Its ChunkFacts carry the counts, the keys it claimed and the to-fix rows
// it holds for the Import inbox. One event per chunk, never one per customer; the imports module
// reads it. Wire alias: `crm.customers_imported.v1`. Tenant-scoped.
type CustomersImportedV1 struct {
	bulkimport.ChunkFacts
	TenantIDClaim uuid.UUID   `json:"tenant_id"`
	LeadIDs       []uuid.UUID `json:"lead_ids"`
}

// Topic returns the canonical wire alias.
func (CustomersImportedV1) Topic() string { return "crm.customers_imported.v1" }

// OccurredAt returns when the chunk committed.
func (e CustomersImportedV1) OccurredAt() time.Time { return e.At }

// TenantID satisfies [TenantScoped].
func (e CustomersImportedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = CustomersImportedV1{}
	_              = register(CustomersImportedV1{})
)

// LeadsImportedV1 — one committed chunk of a leads import (leads workbook), or one retry from the Import
// inbox (ChunkFacts.Retry): the leads it created, complete or incomplete, in the chunk's row order. Its
// ChunkFacts carry the counts, the keys it claimed and the to-fix rows it holds for the Import inbox. One
// event per chunk, never one per lead; the imports module reads it, and CRM's own subscriber turns each
// lead's pending note and next follow-up into the lead's note and one reminder. Wire alias:
// `crm.leads_imported.v1`. Tenant-scoped.
type LeadsImportedV1 struct {
	bulkimport.ChunkFacts
	TenantIDClaim uuid.UUID   `json:"tenant_id"`
	LeadIDs       []uuid.UUID `json:"lead_ids"`
}

// Topic returns the canonical wire alias.
func (LeadsImportedV1) Topic() string { return "crm.leads_imported.v1" }

// OccurredAt returns when the chunk committed.
func (e LeadsImportedV1) OccurredAt() time.Time { return e.At }

// TenantID satisfies [TenantScoped].
func (e LeadsImportedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = LeadsImportedV1{}
	_              = register(LeadsImportedV1{})
)

// FollowUpTouch is the lead a landed follow-up call touched and when the call happened.
type FollowUpTouch struct {
	LeadID uuid.UUID `json:"lead_id"`
	At     time.Time `json:"at"`
}

// FollowUpsImportedV1 — one committed chunk of a lead follow-ups import, or one retry from the Import inbox: the
// calls it created in the chunk's row order, and for each the lead it touched and when, which raises the lead's
// last contact (a past call is not a CallLogged: it makes no callback reminder). Its ChunkFacts carry the
// counts, the keys it claimed and the to-fix rows it holds for the Import inbox. Wire alias:
// `crm.lead_follow_ups_imported.v1`. Tenant-scoped.
type FollowUpsImportedV1 struct {
	bulkimport.ChunkFacts
	TenantIDClaim uuid.UUID       `json:"tenant_id"`
	CallIDs       []uuid.UUID     `json:"call_ids"`
	Touches       []FollowUpTouch `json:"touches"`
}

// Topic returns the canonical wire alias.
func (FollowUpsImportedV1) Topic() string { return "crm.lead_follow_ups_imported.v1" }

// OccurredAt returns when the chunk committed.
func (e FollowUpsImportedV1) OccurredAt() time.Time { return e.At }

// TenantID satisfies [TenantScoped].
func (e FollowUpsImportedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = FollowUpsImportedV1{}
	_              = register(FollowUpsImportedV1{})
)
