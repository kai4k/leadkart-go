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

// RequestPurchaseBody is the purchase request: the lead to buy and what the buyer wants done with it once it is theirs.
// The price is the lead's (ADR 0065 dynamic pricing); the client proposes no amount.
type RequestPurchaseBody struct {
	LeadID string `json:"lead_id"`
}

// PurchaseLeadDto is the lead of a purchase as its buyer sees it: the name masked, the place, the tier. It is null once the
// buyer can no longer see the lead (a failed purchase released it).
type PurchaseLeadDto struct {
	MaskedName string `json:"masked_name"`
	City       string `json:"city"`
	District   string `json:"district"`
	State      string `json:"state"`
	Tier       string `json:"tier"`
}

// PurchaseDto is a purchase as its buyer reads it (the purchase saga, ADR 0086). state is pending, confirmed or
// failed; pricing_mode and amount_paisa are null until the account charged it (the amount is 0 under a free allowance);
// failure_code says why a failed purchase was refused (the account's code, for example allowance_exhausted); crm_lead_id
// is null until the CRM reports the lead landed; stalled is derived on read: pending for at least the stall bound.
type PurchaseDto struct {
	ID                string           `json:"id"`
	LeadID            string           `json:"lead_id"`
	State             string           `json:"state"`
	PricingMode       *string          `json:"pricing_mode"`
	ListPricePaisa    int64            `json:"list_price_paisa"`
	AmountPaisa       *int64           `json:"amount_paisa"`
	FailureCode       *string          `json:"failure_code"`
	PurchasedAt       time.Time        `json:"purchased_at"`
	ConfirmedAt       *time.Time       `json:"confirmed_at"`
	FailedAt          *time.Time       `json:"failed_at"`
	BuyerMembershipID string           `json:"buyer_membership_id"`
	CrmLeadID         *string          `json:"crm_lead_id"`
	CrmLinkedExisting bool             `json:"crm_linked_existing"`
	Lead              *PurchaseLeadDto `json:"lead"`
	Stalled           bool             `json:"stalled"`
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
