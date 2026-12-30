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

// PostedPayable is one opening payable of an [OpeningPayablesPostedV1].
type PostedPayable struct {
	PayableID  uuid.UUID `json:"payable_id"`
	SupplierID uuid.UUID `json:"supplier_id"`
	OpenPaise  int64     `json:"open_paise"`
}

// OpeningPayablesPostedV1 — opening payables were posted: what the company owed suppliers at the cut-over.
// One event per write: an import chunk's entries are one event (ImportID the import). A negative open
// amount is an advance the company paid. Wire alias `purchase.opening_payables_posted.v1`. Tenant-scoped.
type OpeningPayablesPostedV1 struct {
	TenantIDClaim uuid.UUID       `json:"tenant_id"`
	ImportID      uuid.UUID       `json:"import_id,omitzero"`
	Items         []PostedPayable `json:"items"`
	OccurredAtUTC time.Time       `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (OpeningPayablesPostedV1) Topic() string { return "purchase.opening_payables_posted.v1" }

// OccurredAt returns the domain timestamp (the first entry's, when the items were batched).
func (e OpeningPayablesPostedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e OpeningPayablesPostedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = OpeningPayablesPostedV1{}
	_              = register(OpeningPayablesPostedV1{})
)

// OpeningPayableCancelledV1 — an opening payable entered wrong was cancelled: its open amount no longer counts.
// Wire alias `purchase.opening_payable_cancelled.v1`. Tenant-scoped.
type OpeningPayableCancelledV1 struct {
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	PayableID     uuid.UUID `json:"payable_id"`
	SupplierID    uuid.UUID `json:"supplier_id"`
	OpenPaise     int64     `json:"open_paise"`
	Reason        string    `json:"reason"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (OpeningPayableCancelledV1) Topic() string { return "purchase.opening_payable_cancelled.v1" }

// OccurredAt returns the domain timestamp.
func (e OpeningPayableCancelledV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e OpeningPayableCancelledV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = OpeningPayableCancelledV1{}
	_              = register(OpeningPayableCancelledV1{})
)

// batchable is an event the drain merges with its siblings of one write (design 2026-12-12 §4.8).
type batchable interface {
	Event
	// batchKey is what the events of one batch share.
	batchKey() batchKey
	// merge answers the batch with other's items added; other has the same key.
	merge(other batchable) batchable
}

// batchKey is what the events of one batched integration event share.
type batchKey struct {
	topic    string
	tenant   uuid.UUID
	source   string
	importID uuid.UUID
}

func (e SuppliersRegisteredV1) batchKey() batchKey {
	return batchKey{topic: e.Topic(), tenant: e.TenantIDClaim, source: e.Source, importID: e.ImportID}
}

func (e SuppliersRegisteredV1) merge(other batchable) batchable {
	if o, ok := other.(SuppliersRegisteredV1); ok {
		e.Items = append(e.Items, o.Items...)
	}
	return e
}

func (e OpeningPayablesPostedV1) batchKey() batchKey {
	return batchKey{topic: e.Topic(), tenant: e.TenantIDClaim, importID: e.ImportID}
}

func (e OpeningPayablesPostedV1) merge(other batchable) batchable {
	if o, ok := other.(OpeningPayablesPostedV1); ok {
		e.Items = append(e.Items, o.Items...)
	}
	return e
}
