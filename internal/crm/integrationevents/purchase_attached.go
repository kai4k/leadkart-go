package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// CrmPurchaseAttachedV1 — a bought lead the company already held was attached to the lead that holds
// its number, instead of becoming a second lead (design 2.9). The platform links the purchase to
// LeadID and marks it as linked to an existing lead.
//
// Wire alias: `crm.purchase_attached.v1`. Tenant-scoped.
type CrmPurchaseAttachedV1 struct {
	TenantIDClaim  uuid.UUID `json:"tenant_id"`
	PurchaseID     uuid.UUID `json:"purchase_id"`
	PlatformLeadID uuid.UUID `json:"platform_lead_id"`
	LeadID         uuid.UUID `json:"lead_id"`
	OccurredAtUTC  time.Time `json:"occurred_at_utc"`
}

// Topic returns the canonical wire alias.
func (CrmPurchaseAttachedV1) Topic() string { return "crm.purchase_attached.v1" }

// OccurredAt returns the domain timestamp.
func (e CrmPurchaseAttachedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e CrmPurchaseAttachedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = CrmPurchaseAttachedV1{}
	_              = register(CrmPurchaseAttachedV1{})
)
