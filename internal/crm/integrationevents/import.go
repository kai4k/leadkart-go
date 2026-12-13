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
