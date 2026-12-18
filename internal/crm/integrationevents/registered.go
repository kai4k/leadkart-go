package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// RegisteredLead is one lead of a [LeadsRegisteredV1].
type RegisteredLead struct {
	LeadID uuid.UUID `json:"lead_id"`
	Stage  string    `json:"stage"`
	// Assignee is empty at registration: an assignment follows as crm.lead_assigned.v1 in the same write.
	Assignee uuid.UUID `json:"assignee,omitzero"`
	// PhoneE164 is the number the lead holds; empty when it has none. The platform's "already in your CRM"
	// projection keys it (design 2.9).
	PhoneE164 string `json:"phone_e164,omitzero"`
	// PurchaseID is the purchase a bought lead came from; zero for any other source.
	PurchaseID uuid.UUID `json:"purchase_id,omitzero"`
}

// LeadsRegisteredV1 — leads were registered: one event per write, whatever made them (design 2026-12-12
// §4.8). A lead typed in or bought is one item (Source "manual" or "purchased"); a workbook import's chunk is
// one event of its customers (Source "import", ImportID the import). Wire alias `crm.leads_registered.v1`.
// Tenant-scoped.
type LeadsRegisteredV1 struct {
	TenantIDClaim uuid.UUID        `json:"tenant_id"`
	Source        string           `json:"source"`
	ImportID      uuid.UUID        `json:"import_id,omitzero"`
	Items         []RegisteredLead `json:"items"`
	OccurredAtUTC time.Time        `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (LeadsRegisteredV1) Topic() string { return "crm.leads_registered.v1" }

// OccurredAt returns the domain timestamp (the first lead's, when the items were batched).
func (e LeadsRegisteredV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e LeadsRegisteredV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = LeadsRegisteredV1{}
	_              = register(LeadsRegisteredV1{})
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

func (e LeadsRegisteredV1) batchKey() batchKey {
	return batchKey{topic: e.Topic(), tenant: e.TenantIDClaim, source: e.Source, importID: e.ImportID}
}

func (e LeadsRegisteredV1) merge(other batchable) batchable {
	if o, ok := other.(LeadsRegisteredV1); ok {
		e.Items = append(e.Items, o.Items...)
	}
	return e
}
