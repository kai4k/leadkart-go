package integrationevents

import (
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
)

// SuppliersImportedV1 — one committed chunk of a supplier import (workbook importer, ADR 0081), or
// one retry from the Import inbox (ChunkFacts.Retry): the suppliers it created, complete or incomplete,
// in the chunk's row order. Its counts are the chunk's: Created counts the created and incomplete
// rows, Failed the to-fix rows new to the inbox (0 on a retry). One event per chunk, never one per
// supplier; the import log reads it. Wire alias: `purchase.suppliers_imported.v1`. Tenant-scoped.
type SuppliersImportedV1 struct {
	bulkimport.ChunkFacts
	TenantIDClaim uuid.UUID   `json:"tenant_id"`
	SupplierIDs   []uuid.UUID `json:"supplier_ids"`
}

// Topic returns the canonical wire alias.
func (SuppliersImportedV1) Topic() string { return "purchase.suppliers_imported.v1" }

// OccurredAt returns when the chunk committed.
func (e SuppliersImportedV1) OccurredAt() time.Time { return e.At }

// TenantID satisfies [TenantScoped].
func (e SuppliersImportedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = SuppliersImportedV1{}
	_              = register(SuppliersImportedV1{})
)
