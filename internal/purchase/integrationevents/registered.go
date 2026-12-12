package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// RegisteredSupplier is one supplier of a [SuppliersRegisteredV1].
type RegisteredSupplier struct {
	SupplierID uuid.UUID `json:"supplier_id"`
	Kind       string    `json:"kind"`
}

// SuppliersRegisteredV1 — suppliers were registered: one event per write, whatever made them (design
// 2026-12-12 §4.8). A supplier entered by hand is one item (Source "manual"); a workbook import's chunk is
// one event of its suppliers (Source "import", ImportID the import). Wire alias
// `purchase.suppliers_registered.v1`. Tenant-scoped.
type SuppliersRegisteredV1 struct {
	TenantIDClaim uuid.UUID            `json:"tenant_id"`
	Source        string               `json:"source"`
	ImportID      uuid.UUID            `json:"import_id,omitzero"`
	Items         []RegisteredSupplier `json:"items"`
	OccurredAtUTC time.Time            `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (SuppliersRegisteredV1) Topic() string { return "purchase.suppliers_registered.v1" }

// OccurredAt returns the domain timestamp (the first supplier's, when the items were batched).
func (e SuppliersRegisteredV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e SuppliersRegisteredV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = SuppliersRegisteredV1{}
	_              = register(SuppliersRegisteredV1{})
)
