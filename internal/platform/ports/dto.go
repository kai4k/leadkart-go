// Package ports holds the Platform module's inbound concrete adapters (TDL
// canon): HTTP handlers that translate external requests into Application
// command/query calls.
package ports

import "time"

// ----- UnverifiedContact ----------------------------------------------------

// CreateUnverifiedContactRequest is the POST /unverified-contacts wire shape.
// All BRD §5 lead-form fields (locked); snake_case JSON per Stripe/Auth0 parity.
type CreateUnverifiedContactRequest struct {
	ContactName    string   `json:"contact_name"`
	MobileE164     string   `json:"mobile_e164"`
	Email          string   `json:"email,omitzero"`
	Pincode        string   `json:"pincode"`
	City           string   `json:"city"`
	District       string   `json:"district"`
	State          string   `json:"state"`
	Street         string   `json:"street,omitzero"`
	HasDrugLicence bool     `json:"has_drug_licence"`
	HasGst         bool     `json:"has_gst"`
	GstNumber      string   `json:"gst_number,omitzero"`
	HasPan         bool     `json:"has_pan"`
	PanNumber      string   `json:"pan_number,omitzero"`
	BusinessType   string   `json:"business_type"`
	MedicineSystem string   `json:"medicine_system"`
	ProductRanges  []string `json:"product_ranges"`
	DosageForms    []string `json:"dosage_forms"`
	OrderValue     string   `json:"order_value"`
	BuyTimeline    string   `json:"buy_timeline"`
}

// CreateUnverifiedContactResponse — 201 body, ID only.
type CreateUnverifiedContactResponse struct {
	ContactID string `json:"contact_id"`
}

// LogVerificationCallRequest is the POST .../{id}/calls wire shape.
type LogVerificationCallRequest struct {
	Outcome               string    `json:"outcome"`
	Notes                 string    `json:"notes,omitzero"`
	CallbackWindowStartAt time.Time `json:"callback_window_start_at,omitzero"`
	CallbackWindowEndAt   time.Time `json:"callback_window_end_at,omitzero"`
}

// LogVerificationCallResponse — 201 body, call ID.
type LogVerificationCallResponse struct {
	CallID string `json:"call_id"`
}

// VerifyUnverifiedContactRequest — empty body (intent comes from URL).
type VerifyUnverifiedContactRequest struct{}

// VerifyUnverifiedContactResponse — 201 body, new PlatformLead ID.
type VerifyUnverifiedContactResponse struct {
	PlatformLeadID string `json:"platform_lead_id"`
}

// RejectUnverifiedContactRequest carries the audit reason.
type RejectUnverifiedContactRequest struct {
	Reason string `json:"reason"`
}

// UnverifiedContactDto is the GET /unverified-contacts wire shape.
type UnverifiedContactDto struct {
	ID                    string `json:"id"`
	State                 string `json:"state"`
	ContactName           string `json:"contact_name"`
	MobileE164            string `json:"mobile_e164"`
	City                  string `json:"city"`
	StateGeo              string `json:"state_geo"`
	CreatedAt             string `json:"created_at"`
	CreatedByMembershipID string `json:"created_by_membership_id"`
}

// ListUnverifiedContactsResponse is the cursor-paginated envelope
// (mirrors pagination.Page[T]).
type ListUnverifiedContactsResponse struct {
	Items      []UnverifiedContactDto `json:"items"`
	HasMore    bool                   `json:"has_more"`
	NextCursor string                 `json:"next_cursor,omitzero"`
}

// ----- Marketplace ----------------------------------------------------------

// MarketplaceLeadDto is the GET /marketplace/leads wire shape. Excludes
// email/GST/PAN — those are revealed only post-purchase (prospect privacy).
type MarketplaceLeadDto struct {
	ID             string    `json:"id"`
	ContactName    string    `json:"contact_name"`
	City           string    `json:"city"`
	District       string    `json:"district"`
	State          string    `json:"state"`
	Pincode        string    `json:"pincode"`
	HasDrugLicence bool      `json:"has_drug_licence"`
	HasGst         bool      `json:"has_gst"`
	GstVerified    bool      `json:"gst_verified"`
	HasPan         bool      `json:"has_pan"`
	BusinessType   string    `json:"business_type"`
	MedicineSystem string    `json:"medicine_system"`
	ProductRanges  []string  `json:"product_ranges"`
	DosageForms    []string  `json:"dosage_forms"`
	OrderValue     string    `json:"order_value"`
	BuyTimeline    string    `json:"buy_timeline"`
	VerifiedAt     time.Time `json:"verified_at"`
}

// BrowseMarketplaceResponse — paginated wire envelope.
type BrowseMarketplaceResponse struct {
	Items      []MarketplaceLeadDto `json:"items"`
	HasMore    bool                 `json:"has_more"`
	NextCursor string               `json:"next_cursor,omitzero"`
}

// PurchaseLeadRequest is the purchase body: the lead to buy. The price is computed
// server-side at purchase time (ADR 0065 dynamic pricing) — the client does
// not propose an amount.
type PurchaseLeadRequest struct {
	LeadID string `json:"lead_id"`
}

// PurchaseLeadResponse — 201 body. AmountPaisa is the computed price the buyer
// was charged (snapshotted on the lead_purchases row).
type PurchaseLeadResponse struct {
	PurchaseID     string `json:"purchase_id"`
	PlatformLeadID string `json:"platform_lead_id"`
	AmountPaisa    int64  `json:"amount_paisa"`
}

// ----- Lead wallet ----------------------------------------------------------

// LeadWalletResponse — 200 body of GET /api/v1/lead-wallet: the company's entitlement, what it has used and its
// wallet (paisa). A null allowance_total / allowance_left is unlimited; block is why buying is refused today, null
// when nothing blocks.
type LeadWalletResponse struct {
	TenantID       string  `json:"tenant_id"`
	CompanyName    string  `json:"company_name"`
	Mode           string  `json:"mode"`
	AllowanceTotal *int    `json:"allowance_total"`
	AllowanceUsed  int     `json:"allowance_used"`
	AllowanceLeft  *int    `json:"allowance_left"`
	EndsOn         *string `json:"ends_on"`
	DailyCap       *int    `json:"daily_cap"`
	UsedToday      int     `json:"used_today"`
	BalancePaisa   int64   `json:"balance_paisa"`
	Block          *string `json:"block"`
}

// ----- Lead entitlements (staff) --------------------------------------------

// EntitlementDto is one company's entitlement as staff read it: what they set and what the company has used. A null
// allowance_total / allowance_left is unlimited; ends_on and daily_cap null are none.
type EntitlementDto struct {
	TenantID       string  `json:"tenant_id"`
	CompanyName    string  `json:"company_name"`
	Slug           string  `json:"slug"`
	Mode           string  `json:"mode"`
	AllowanceTotal *int    `json:"allowance_total"`
	AllowanceUsed  int     `json:"allowance_used"`
	AllowanceLeft  *int    `json:"allowance_left"`
	EndsOn         *string `json:"ends_on"`
	DailyCap       *int    `json:"daily_cap"`
	UsedToday      int     `json:"used_today"`
	SetAt          *string `json:"set_at"`
	SetByPersonID  *string `json:"set_by_person_id"`
}

// ListEntitlementsResponse is a page of entitlements; sort is the sort the server applied.
type ListEntitlementsResponse struct {
	Items      []EntitlementDto `json:"items"`
	HasMore    bool             `json:"has_more"`
	NextCursor string           `json:"next_cursor,omitzero"`
	Sort       string           `json:"sort"`
}

// SetEntitlementRequest is the PUT body: the whole entitlement and the reason for it (1 to 500 characters).
type SetEntitlementRequest struct {
	Mode           string  `json:"mode"`
	AllowanceTotal *int    `json:"allowance_total"`
	EndsOn         *string `json:"ends_on"`
	DailyCap       *int    `json:"daily_cap"`
	Reason         string  `json:"reason"`
}
