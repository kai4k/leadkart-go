package integrationevents

import (
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
)

// ProductsImportedV1 — one committed chunk of a products import (workbook importer, plan
// 2026-12-09): the products it created, complete or incomplete, in the chunk's row order, and the
// chunk's counts (ChunkFacts: Failed is the rows held in the import's inbox). One event per chunk,
// never one per product. Wire alias: `inventory.products_imported.v1`. Tenant-scoped.
type ProductsImportedV1 struct {
	bulkimport.ChunkFacts
	TenantIDClaim uuid.UUID   `json:"tenant_id"`
	ProductIDs    []uuid.UUID `json:"product_ids"`
}

// Topic returns the canonical wire alias.
func (ProductsImportedV1) Topic() string { return "inventory.products_imported.v1" }

// OccurredAt returns when the chunk committed.
func (e ProductsImportedV1) OccurredAt() time.Time { return e.At }

// TenantID satisfies [TenantScoped].
func (e ProductsImportedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// BatchesImportedV1 — one committed chunk of a batches import: the batches it created, in the
// chunk's row order (their opening stock posted as one inbound movement each, no per-movement
// event), and the chunk's counts. Wire alias: `inventory.batches_imported.v1`. Tenant-scoped.
type BatchesImportedV1 struct {
	bulkimport.ChunkFacts
	TenantIDClaim uuid.UUID   `json:"tenant_id"`
	BatchIDs      []uuid.UUID `json:"batch_ids"`
}

// Topic returns the canonical wire alias.
func (BatchesImportedV1) Topic() string { return "inventory.batches_imported.v1" }

// OccurredAt returns when the chunk committed.
func (e BatchesImportedV1) OccurredAt() time.Time { return e.At }

// TenantID satisfies [TenantScoped].
func (e BatchesImportedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = ProductsImportedV1{}
	_ TenantScoped = BatchesImportedV1{}

	_ = register(ProductsImportedV1{})
	_ = register(BatchesImportedV1{})
)
