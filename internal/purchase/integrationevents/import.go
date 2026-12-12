package integrationevents

import (
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
)

// SuppliersImportedV1 — one committed chunk of a supplier import (workbook importer, ADR 0081), or
// one retry of held rows (ChunkFacts.Retry): the suppliers it created, complete or incomplete, in the
// chunk's row order. Its counts are the chunk's: Created counts the created and incomplete rows, Failed
// every to-fix row (0 on a retry). It is the one feed of the import log and the Import inbox (design
// 2026-12-12 §4.2.3): ChunkFacts carries a claim per landed row, the to-fix rows to hold, the retried
// rows' outcomes and the kinds a retry may cascade to. One event per chunk, never one per supplier. Wire alias: `purchase.suppliers_imported.v1`. Tenant-scoped.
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

// OpeningPayablesImportedV1 — one committed chunk of an opening_payables import (workbook importer, ADR
// 0081), or one retry of held rows (ChunkFacts.Retry): the opening payables it posted, in the chunk's row
// order. As [SuppliersImportedV1], it is the one feed of the import log and the Import inbox, and carries
// the chunk's claims, to-fix rows, retried rows and cascade kinds. One event per chunk. Wire alias
// `purchase.opening_payables_imported.v1`. Tenant-scoped.
type OpeningPayablesImportedV1 struct {
	bulkimport.ChunkFacts
	TenantIDClaim uuid.UUID   `json:"tenant_id"`
	PayableIDs    []uuid.UUID `json:"payable_ids"`
}

// Topic returns the canonical wire alias.
func (OpeningPayablesImportedV1) Topic() string { return "purchase.opening_payables_imported.v1" }

// OccurredAt returns when the chunk committed.
func (e OpeningPayablesImportedV1) OccurredAt() time.Time { return e.At }

// TenantID satisfies [TenantScoped].
func (e OpeningPayablesImportedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = OpeningPayablesImportedV1{}
	_              = register(OpeningPayablesImportedV1{})
)
