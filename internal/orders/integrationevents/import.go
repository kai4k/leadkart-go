package integrationevents

import (
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
)

// CustomerAccountsImportedV1 — one landed chunk of a customer_accounts import (ADR 0081): its counts
// for the import log and the customers it created (CRM leads, converted, source imported; in row
// order). One event per chunk, never one per customer; CRM emits no crm.lead_converted.v1 for them,
// so no follow-up task is opened. A retry from the Import inbox carries Retry. Wire alias:
// `orders.customer_accounts_imported.v1`. Tenant-scoped.
type CustomerAccountsImportedV1 struct {
	bulkimport.ChunkFacts
	TenantID string      `json:"tenant_id"`
	LeadIDs  []uuid.UUID `json:"lead_ids"`
}

// TopicCustomerAccountsImportedV1 is the canonical wire alias.
const TopicCustomerAccountsImportedV1 = "orders.customer_accounts_imported.v1"

// Topic returns the canonical wire alias.
func (CustomerAccountsImportedV1) Topic() string { return TopicCustomerAccountsImportedV1 }

// OccurredAt returns when the chunk landed.
func (e CustomerAccountsImportedV1) OccurredAt() time.Time { return e.At }

// TenantIDString satisfies [TenantScoped].
func (e CustomerAccountsImportedV1) TenantIDString() string { return e.TenantID }

var (
	_ TenantScoped = CustomerAccountsImportedV1{}
	_              = register(CustomerAccountsImportedV1{})
)
