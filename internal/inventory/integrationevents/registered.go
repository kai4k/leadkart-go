package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// ProductsRegisteredV1 - products came to exist, by hand or by an import chunk: one event for every
// product one write registered (one product made by hand; one chunk's products), never one per
// product. ImportID is the import that landed them (zero for a product made by hand). Consumers: audit,
// search index, the Imports inbox. Wire alias: `inventory.products_registered.v1`. Tenant-scoped.
type ProductsRegisteredV1 struct {
	Source string `json:"source"`
	// CreatedByMembershipID is the member who registered the records; absent for LeadKart staff. Optional (additive).
	CreatedByMembershipID uuid.UUID               `json:"created_by_membership_id,omitzero"`
	ImportID              uuid.UUID               `json:"import_id,omitzero"`
	TenantIDClaim         uuid.UUID               `json:"tenant_id"`
	Items                 []ProductRegisteredItem `json:"items"`
	OccurredAtUTC         time.Time               `json:"occurred_at_utc"`
}

// ProductRegisteredItem is one product of a [ProductsRegisteredV1].
type ProductRegisteredItem struct {
	ProductID uuid.UUID `json:"product_id"`
}

// Topic returns the canonical wire alias.
func (ProductsRegisteredV1) Topic() string { return "inventory.products_registered.v1" }

// OccurredAt returns the domain timestamp.
func (e ProductsRegisteredV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e ProductsRegisteredV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// BatchesRegisteredV1 - batches came to exist, by hand or by an import chunk: one event for every batch
// one write registered. Each item carries the opening stock the batch was saved with. Wire alias:
// `inventory.batches_registered.v1`. Tenant-scoped.
type BatchesRegisteredV1 struct {
	Source string `json:"source"`
	// CreatedByMembershipID is the member who registered the records; absent for LeadKart staff. Optional (additive).
	CreatedByMembershipID uuid.UUID             `json:"created_by_membership_id,omitzero"`
	ImportID              uuid.UUID             `json:"import_id,omitzero"`
	TenantIDClaim         uuid.UUID             `json:"tenant_id"`
	Items                 []BatchRegisteredItem `json:"items"`
	OccurredAtUTC         time.Time             `json:"occurred_at_utc"`
}

// BatchRegisteredItem is one batch of a [BatchesRegisteredV1].
type BatchRegisteredItem struct {
	BatchID    uuid.UUID `json:"batch_id"`
	ProductID  uuid.UUID `json:"product_id"`
	OpeningQty int64     `json:"opening_qty"`
}

// Topic returns the canonical wire alias.
func (BatchesRegisteredV1) Topic() string { return "inventory.batches_registered.v1" }

// OccurredAt returns the domain timestamp.
func (e BatchesRegisteredV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e BatchesRegisteredV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// CoalesceRegistered merges the registered events of one write: the [ProductsRegisteredV1] that share
// a source, import and tenant become one event whose items keep their order (so do the batches'); every
// other event stays where it is. The repository adapters call it on a write's mapped events, so a chunk
// of N products is one event, not N.
func CoalesceRegistered(events []Event) []Event {
	type key struct {
		source string
		imp    uuid.UUID
		tenant uuid.UUID
		batch  bool
	}
	at := map[key]int{}
	out := make([]Event, 0, len(events))
	for _, ev := range events {
		switch e := ev.(type) {
		case ProductsRegisteredV1:
			k := key{e.Source, e.ImportID, e.TenantIDClaim, false}
			if i, ok := at[k]; ok {
				if m, ok := out[i].(ProductsRegisteredV1); ok {
					m.Items = append(m.Items, e.Items...)
					out[i] = m
					continue
				}
			}
			at[k] = len(out)
		case BatchesRegisteredV1:
			k := key{e.Source, e.ImportID, e.TenantIDClaim, true}
			if i, ok := at[k]; ok {
				if m, ok := out[i].(BatchesRegisteredV1); ok {
					m.Items = append(m.Items, e.Items...)
					out[i] = m
					continue
				}
			}
			at[k] = len(out)
		}
		out = append(out, ev)
	}
	return out
}

var (
	_ TenantScoped = ProductsRegisteredV1{}
	_ TenantScoped = BatchesRegisteredV1{}

	_ = register(ProductsRegisteredV1{})
	_ = register(BatchesRegisteredV1{})
)
