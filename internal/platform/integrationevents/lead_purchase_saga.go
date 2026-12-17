package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// The lead purchase saga (ADR 0086): a company requests a purchase on the lead (a slot is held, the purchase is pending);
// the company's lead account answers charged or declined; the lead then confirms or fails the purchase. Every event is
// TenantScoped to the buying company. The account's answer is final.

// LeadPurchaseRequestedV1 signals a company took a slot on a lead and asks its account to pay. ListPricePaisa is the
// price at the moment of the request; the account decides what is charged (a free allowance charges 0).
type LeadPurchaseRequestedV1 struct {
	PurchaseID              string    `json:"purchase_id"`
	TenantIDClaim           uuid.UUID `json:"tenant_id"`
	PlatformLeadID          string    `json:"platform_lead_id"`
	RequestedByMembershipID string    `json:"requested_by_membership_id"`
	ListPricePaisa          int64     `json:"list_price_paisa"`
	AssignToMembershipID    string    `json:"assign_to_membership_id,omitzero"`
	ConfirmInCrm            bool      `json:"confirm_in_crm,omitzero"`
	OccurredAtUTC           time.Time `json:"occurred_at_utc"`
}

// Topic returns the wire alias.
func (LeadPurchaseRequestedV1) Topic() string { return "platform.lead_purchase_requested.v1" }

// OccurredAt returns the domain timestamp.
func (e LeadPurchaseRequestedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e LeadPurchaseRequestedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// LeadPurchaseChargedV1 signals the company's account took the purchase: the mode it was taken in (complimentary,
// allowance or paid) and the amount charged (0 under a free allowance).
type LeadPurchaseChargedV1 struct {
	PurchaseID     string    `json:"purchase_id"`
	TenantIDClaim  uuid.UUID `json:"tenant_id"`
	PlatformLeadID string    `json:"platform_lead_id"`
	PricingMode    string    `json:"pricing_mode"`
	AmountPaisa    int64     `json:"amount_paisa"`
	ListPricePaisa int64     `json:"list_price_paisa"`
	// AllowanceTotal and AllowanceLeft are absent for an unlimited allowance, and on an answer repeated from the ledger
	// (the entry records what was charged, not the entitlement as it was).
	AllowanceTotal  *int      `json:"allowance_total,omitzero"`
	AllowanceLeft   *int      `json:"allowance_left,omitzero"`
	DailyCapReached bool      `json:"daily_cap_reached,omitzero"`
	OccurredAtUTC   time.Time `json:"occurred_at_utc"`
}

// Topic returns the wire alias.
func (LeadPurchaseChargedV1) Topic() string { return "platform.lead_purchase_charged.v1" }

// OccurredAt returns the domain timestamp.
func (e LeadPurchaseChargedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e LeadPurchaseChargedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// LeadPurchaseDeclinedV1 signals the company's account refused the purchase, with the refusal's code (for example
// allowance_exhausted). The refusal is final: the account recorded it, and a redelivery changes nothing.
type LeadPurchaseDeclinedV1 struct {
	PurchaseID     string    `json:"purchase_id"`
	TenantIDClaim  uuid.UUID `json:"tenant_id"`
	PlatformLeadID string    `json:"platform_lead_id"`
	Code           string    `json:"code"`
	OccurredAtUTC  time.Time `json:"occurred_at_utc"`
}

// Topic returns the wire alias.
func (LeadPurchaseDeclinedV1) Topic() string { return "platform.lead_purchase_declined.v1" }

// OccurredAt returns the domain timestamp.
func (e LeadPurchaseDeclinedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e LeadPurchaseDeclinedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// LeadPurchaseFailedV1 signals the lead failed the purchase after the account's refusal and released the slot.
type LeadPurchaseFailedV1 struct {
	PurchaseID     string    `json:"purchase_id"`
	TenantIDClaim  uuid.UUID `json:"tenant_id"`
	PlatformLeadID string    `json:"platform_lead_id"`
	MembershipID   string    `json:"membership_id"`
	Code           string    `json:"code"`
	OccurredAtUTC  time.Time `json:"occurred_at_utc"`
}

// Topic returns the wire alias.
func (LeadPurchaseFailedV1) Topic() string { return "platform.lead_purchase_failed.v1" }

// OccurredAt returns the domain timestamp.
func (e LeadPurchaseFailedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

// TenantID satisfies [TenantScoped].
func (e LeadPurchaseFailedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

// LeadListingChangedV1 signals staff changed what a lead is listed with (its GST check, tier, price, note, listing state
// or verification). Platform-scoped: the lead's listing is not a company's.
type LeadListingChangedV1 struct {
	platformMarker

	PlatformLeadID string    `json:"platform_lead_id"`
	What           string    `json:"what"`
	ByMembershipID string    `json:"by_membership_id,omitzero"`
	Reason         string    `json:"reason,omitzero"`
	OccurredAtUTC  time.Time `json:"occurred_at_utc"`
}

// Topic returns the wire alias.
func (LeadListingChangedV1) Topic() string { return "platform.lead_listing_changed.v1" }

// OccurredAt returns the domain timestamp.
func (e LeadListingChangedV1) OccurredAt() time.Time { return e.OccurredAtUTC }

var (
	_ TenantScoped = LeadPurchaseRequestedV1{}
	_ TenantScoped = LeadPurchaseChargedV1{}
	_ TenantScoped = LeadPurchaseDeclinedV1{}
	_ TenantScoped = LeadPurchaseFailedV1{}
	_ Platform     = LeadListingChangedV1{}
	_              = register(LeadPurchaseRequestedV1{})
	_              = register(LeadPurchaseChargedV1{})
	_              = register(LeadPurchaseDeclinedV1{})
	_              = register(LeadPurchaseFailedV1{})
	_              = register(LeadListingChangedV1{})
)
