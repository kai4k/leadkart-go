package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// CustomerPhone is one customer of a [CustomerPhonesSetV1].
type CustomerPhone struct {
	LeadID    uuid.UUID `json:"lead_id"`
	PhoneE164 string    `json:"phone_e164"`
}

// CustomerPhonesSetV1 — customers of the company have these phones now (converted, imported as converted, or the number was
// corrected): one event per write. Platform hides the listings of these numbers from the company (PBI-19). Wire alias
// `crm.customer_phones_set.v1`. Tenant-scoped.
type CustomerPhonesSetV1 struct {
	TenantIDClaim uuid.UUID       `json:"tenant_id"`
	Items         []CustomerPhone `json:"items"`
	OccurredAtUTC time.Time       `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (CustomerPhonesSetV1) Topic() string { return "crm.customer_phones_set.v1" }

// OccurredAt returns the domain timestamp (the first customer's, when the items were batched).
func (e CustomerPhonesSetV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e CustomerPhonesSetV1) TenantID() uuid.UUID { return e.TenantIDClaim }

func (e CustomerPhonesSetV1) batchKey() batchKey {
	return batchKey{topic: e.Topic(), tenant: e.TenantIDClaim}
}

func (e CustomerPhonesSetV1) merge(other batchable) batchable {
	if o, ok := other.(CustomerPhonesSetV1); ok {
		e.Items = append(e.Items, o.Items...)
	}
	return e
}

var (
	_ TenantScoped = CustomerPhonesSetV1{}
	_              = register(CustomerPhonesSetV1{})
)
