package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// CrmLeadRoutedV1 — the company's distribution rules chose a member for a new lead (design call 23). The assignment follows as its
// own step on this event (one aggregate per transaction); RuleIndex is the rule that took the lead, -1 for the fallback member.
//
// Wire alias: `crm.lead_routed.v1`. Tenant-scoped.
type CrmLeadRoutedV1 struct {
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	LeadID        uuid.UUID `json:"lead_id"`
	Member        uuid.UUID `json:"member"`
	RuleIndex     int       `json:"rule_index"`
	// BatchID is the import that landed the lead; zero for any other. The assignment rides it, so a routed import is told once per batch.
	BatchID       uuid.UUID `json:"batch_id,omitzero"`
	OccurredAtUTC time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (CrmLeadRoutedV1) Topic() string { return "crm.lead_routed.v1" }

// OccurredAt returns the domain timestamp.
func (e CrmLeadRoutedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e CrmLeadRoutedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = CrmLeadRoutedV1{}
	_              = register(CrmLeadRoutedV1{})
)
