package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// LeadEntitlementSetV1 signals that LeadKart staff set a company's entitlement (pricing mode, free allowance, end
// date, daily cap). TenantScoped to that company. Optional limits are absent for an unlimited or paid entitlement;
// EndsOn is a date, YYYY-MM-DD. SetByPersonID is the operator person; Reason is the staff reason (1-500 characters).
//
// It replaces platform.lead_credit_adjusted.v1 (ADR 0082): credits and top-ups are retired.
type LeadEntitlementSetV1 struct {
	TenantIDClaim  uuid.UUID `json:"tenant_id"`
	Mode           string    `json:"mode"`
	AllowanceTotal *int      `json:"allowance_total,omitzero"`
	EndsOn         string    `json:"ends_on,omitzero"`
	DailyCap       *int      `json:"daily_cap,omitzero"`
	SetByPersonID  string    `json:"set_by_person_id"`
	Reason         string    `json:"reason"`
	OccurredAtUTC  time.Time `json:"occurred_at_utc"`
}

// Topic returns the wire alias.
func (LeadEntitlementSetV1) Topic() string { return "platform.lead_entitlement_set.v1" }

// OccurredAt returns the domain timestamp.
func (e LeadEntitlementSetV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e LeadEntitlementSetV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = LeadEntitlementSetV1{}
	_              = register(LeadEntitlementSetV1{})
)
