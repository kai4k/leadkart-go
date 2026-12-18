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

// CreateUnverifiedContactResponse is the 201 body: the new contact as its GET answers it (ADR 0074), and warnings
// (previously_rejected: a contact with the same mobile number was rejected before; staff are warned, never refused). When the
// read after the write fails the answer is 201 {id} alone.
type CreateUnverifiedContactResponse struct {
	ContactDetailDto
	Warnings []string `json:"warnings"`
}

// EditUnverifiedContactRequest is the PATCH body: the whole form again (every field of the create body).
type EditUnverifiedContactRequest = CreateUnverifiedContactRequest

// DoNotContactRequest is the body of setting or lifting the mark: why.
type DoNotContactRequest struct {
	Reason string `json:"reason"`
}

// LogVerificationCallRequest is the POST .../{id}/calls wire shape.
type LogVerificationCallRequest struct {
	Outcome               string    `json:"outcome"`
	Notes                 string    `json:"notes,omitzero"`
	CallbackWindowStartAt time.Time `json:"callback_window_start_at,omitzero"`
	CallbackWindowEndAt   time.Time `json:"callback_window_end_at,omitzero"`
	// ConsentGiven answers the one consent question; omit it when the call did not ask.
	ConsentGiven *bool `json:"consent_given,omitzero"`
}

// LogVerificationCallResponse — 201 body, call ID.
type LogVerificationCallResponse struct {
	CallID string `json:"call_id"`
}

// VerifyUnverifiedContactRequest is the POST .../{id}/verify body: what the lead is published with. Consent is required.
type VerifyUnverifiedContactRequest struct {
	Tier               string `json:"tier"`
	SaleLimit          *int   `json:"sale_limit,omitzero"`
	PriceOverridePaisa *int64 `json:"price_override_paisa,omitzero"`
	GstVerified        bool   `json:"gst_verified"`
	ConsentGiven       bool   `json:"consent_given"`
	PublicNote         string `json:"public_note,omitzero"`
}

// RejectUnverifiedContactRequest carries the closed-set reason code and the words staff typed.
type RejectUnverifiedContactRequest struct {
	ReasonCode string `json:"reason_code"`
	Reason     string `json:"reason"`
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
	DoNotContact          bool   `json:"do_not_contact"`
	// CallbackAt and CallbackEndAt are the busy window, null outside it.
	CallbackAt    *time.Time `json:"callback_at"`
	CallbackEndAt *time.Time `json:"callback_end_at"`
}

// ListUnverifiedContactsResponse is the cursor-paginated envelope
// (mirrors pagination.Page[T]); sort echoes the order the page is in. A list read walks at most a fixed number of index rows (the list
// scan budget), so a page may be SHORT, even EMPTY, with has_more true: next_cursor then stands on the last row the read scanned, and the
// client asks for the next page until has_more is false.
type ListUnverifiedContactsResponse struct {
	Items      []UnverifiedContactDto `json:"items"`
	HasMore    bool                   `json:"has_more"`
	NextCursor string                 `json:"next_cursor,omitzero"`
	Sort       string                 `json:"sort"`
	// View is what the request's q made the list: browse (no search), name (a name search) or number (a mobile number's holders). It decides
	// the sorts the list offers, so the web need not parse a number to know them.
	View string `json:"view"`
}

// ContactHolderDto is who else holds a contact's mobile number: another contact or a lead, with its state and when it came to be.
type ContactHolderDto struct {
	Kind  string    `json:"kind"`
	ID    string    `json:"id"`
	State string    `json:"state"`
	At    time.Time `json:"at"`
}

// DoNotContactDto is the do-not-contact mark of a contact.
type DoNotContactDto struct {
	On                bool       `json:"on"`
	Reason            string     `json:"reason"`
	SetAt             *time.Time `json:"set_at"`
	SetByMembershipID *string    `json:"set_by_membership_id"`
}

// ContactDetailDto is one contact as the supply console reads it: the list fields, the whole form (personal data included:
// the console is platform staff only), the mark, the other holders of the mobile number, the number of calls and the lead the
// contact became (null until verified).
type ContactDetailDto struct {
	UnverifiedContactDto
	RejectionReason string `json:"rejection_reason"`
	// RejectionReasonCode is the closed-set reason a rejected contact carries; empty otherwise.
	RejectionReasonCode string `json:"rejection_reason_code"`
	// Publishing is true while the verified contact has the id of a lead that is not yet written (the publish step runs by event).
	Publishing       bool               `json:"publishing"`
	Email            string             `json:"email"`
	Pincode          string             `json:"pincode"`
	District         string             `json:"district"`
	Street           string             `json:"street"`
	HasDrugLicence   bool               `json:"has_drug_licence"`
	HasGst           bool               `json:"has_gst"`
	GstNumber        string             `json:"gst_number"`
	HasPan           bool               `json:"has_pan"`
	PanNumber        string             `json:"pan_number"`
	BusinessType     string             `json:"business_type"`
	MedicineSystem   string             `json:"medicine_system"`
	ProductRanges    []string           `json:"product_ranges"`
	DosageForms      []string           `json:"dosage_forms"`
	OrderValue       string             `json:"order_value"`
	BuyTimeline      string             `json:"buy_timeline"`
	PlatformLeadID   *string            `json:"platform_lead_id"`
	VerifiedAt       *time.Time         `json:"verified_at"`
	RejectedAt       *time.Time         `json:"rejected_at"`
	DoNotContactMark DoNotContactDto    `json:"do_not_contact_mark"`
	Duplicates       []ContactHolderDto `json:"duplicates"`
	// DuplicatesMore is true when the number has more holders than the duplicates listed (the oldest 50).
	DuplicatesMore bool `json:"duplicates_more"`
	CallsCount     int  `json:"calls_count"`
}

// CallbackWindowDto is the window a busy call asked to be called back in.
type CallbackWindowDto struct {
	StartAt time.Time `json:"start_at"`
	EndAt   time.Time `json:"end_at"`
}

// VerificationCallDto is one logged call: the outcome, the notes, the callback window (null unless busy), when and by whom.
type VerificationCallDto struct {
	ID                   string             `json:"id"`
	Outcome              string             `json:"outcome"`
	Notes                string             `json:"notes"`
	CallbackWindow       *CallbackWindowDto `json:"callback_window"`
	LoggedAt             time.Time          `json:"logged_at"`
	LoggedByMembershipID string             `json:"logged_by_membership_id"`
	// ConsentGiven is the call's answer to the consent question; null when it did not ask.
	ConsentGiven *bool `json:"consent_given"`
}

// ListContactCallsResponse is the cursor-paginated envelope of a contact's calls.
type ListContactCallsResponse struct {
	Items      []VerificationCallDto `json:"items"`
	HasMore    bool                  `json:"has_more"`
	NextCursor string                `json:"next_cursor,omitzero"`
	Sort       string                `json:"sort"`
}

// ----- Marketplace ----------------------------------------------------------

// RequestPurchaseBody is the purchase request: the lead to buy and what the buyer wants done with it once it is theirs.
// The price is the lead's (ADR 0065 dynamic pricing); the client proposes no amount.
type RequestPurchaseBody struct {
	LeadID string `json:"lead_id"`
	// ConfirmInCrm says the buyer knows a lead of the company already holds this number and buys it anyway.
	ConfirmInCrm bool `json:"confirm_in_crm,omitzero"`
	// AssignToMembershipID is the member who receives the lead in the CRM once it is bought; empty leaves it in the company's pool.
	// Naming anyone but the buyer needs crm.leads.assign, and the member must be one the buyer may assign to.
	AssignToMembershipID string `json:"assign_to_membership_id,omitzero"`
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

// QuoteDto is what buying the lead costs the company asking, by its account's mode: complimentary is 0 to pay with the
// list price beside it, paid is the list price.
type QuoteDto struct {
	PricingMode    string `json:"pricing_mode"`
	AmountPaisa    int64  `json:"amount_paisa"`
	ListPricePaisa int64  `json:"list_price_paisa"`
}

// MarketplaceLeadDto is a lead as a company that has not bought it sees it (GET /marketplace/leads): the name and the
// pincode masked, the place, the facts staff verified, what it would cost and how many companies hold it. No email,
// mobile, GSTIN, PAN, street or full pincode is in it, and none is read to build it. `in_crm` is not here yet: it follows
// when the CRM reports the numbers a company holds (Task 12).
type MarketplaceLeadDto struct {
	ID             string    `json:"id"`
	MaskedName     string    `json:"masked_name"`
	City           string    `json:"city"`
	District       string    `json:"district"`
	State          string    `json:"state"`
	PincodeMasked  string    `json:"pincode_masked"`
	BusinessType   string    `json:"business_type"`
	MedicineSystem string    `json:"medicine_system"`
	ProductRanges  []string  `json:"product_ranges"`
	DosageForms    []string  `json:"dosage_forms"`
	OrderValue     string    `json:"order_value"`
	BuyTimeline    string    `json:"buy_timeline"`
	HasDrugLicence bool      `json:"has_drug_licence"`
	HasGst         bool      `json:"has_gst"`
	GstVerified    bool      `json:"gst_verified"`
	Tier           string    `json:"tier"`
	Quote          QuoteDto  `json:"quote"`
	Buyers         int       `json:"buyers"`
	SaleLimit      int       `json:"sale_limit"`
	SlotsLeft      int       `json:"slots_left"`
	Exclusive      bool      `json:"exclusive"`
	LastVerifiedAt time.Time `json:"last_verified_at"`
	VerifiedVia    string    `json:"verified_via"`
	InCrm          bool      `json:"in_crm"`
}

// BrowseMarketplaceResponse is a page of the leads a company may still buy. account_block is why the company's account
// may not buy now (null when nothing blocks): the quote stays what it would cost either way.
type BrowseMarketplaceResponse struct {
	Items        []MarketplaceLeadDto `json:"items"`
	HasMore      bool                 `json:"has_more"`
	NextCursor   string               `json:"next_cursor,omitzero"`
	Sort         string               `json:"sort"`
	AccountBlock *string              `json:"account_block"`
}

// VerificationCallItemDto is one entry of a lead's verification history: when, and how it ended. No note, no staff member.
type VerificationCallItemDto struct {
	At      time.Time `json:"at"`
	Outcome string    `json:"outcome"`
}

// QuoteBreakdownDto is how the list price comes about: the base, the discount the buyers already on the lead earned, the
// list price and what the company pays by its account's mode.
type QuoteBreakdownDto struct {
	BasePaisa         int64  `json:"base_paisa"`
	VolumeDiscountBps int    `json:"volume_discount_bps"`
	ListPricePaisa    int64  `json:"list_price_paisa"`
	PricingMode       string `json:"pricing_mode"`
	AmountPaisa       int64  `json:"amount_paisa"`
}

// MarketplaceLeadDetailDto is a lead in full as a company sees it: the card, the note staff wrote for buyers, whether the
// contact's consent is recorded, the verification history, the price build-up and, when the company holds the lead, its
// purchase (null when the caller may not read it).
type MarketplaceLeadDetailDto struct {
	MarketplaceLeadDto
	PublicNote        string                    `json:"public_note"`
	ConsentRecorded   bool                      `json:"consent_recorded"`
	VerificationCalls []VerificationCallItemDto `json:"verification_calls"`
	QuoteBreakdown    QuoteBreakdownDto         `json:"quote_breakdown"`
	Owned             bool                      `json:"owned"`
	Purchase          *PurchaseDto              `json:"purchase"`
}

// ListPurchasesResponse is a page of My purchases: every purchase of the company, a failed one with its failure_code and no lead.
type ListPurchasesResponse struct {
	Items      []PurchaseDto `json:"items"`
	HasMore    bool          `json:"has_more"`
	NextCursor string        `json:"next_cursor,omitzero"`
	Sort       string        `json:"sort"`
}

// WalletEntryLeadDto is the lead of an entry as the company that still owns it sees it.
type WalletEntryLeadDto struct {
	MaskedName string `json:"masked_name"`
	City       string `json:"city"`
}

// LeadWalletEntryDto is one line of the allowance statement: a free use of the allowance (kind complimentary_use) or a
// charge (kind charge). A declined request moved nothing and is not a line. lead_id and lead are null once the company no
// longer owns the lead.
type LeadWalletEntryDto struct {
	ID                 string              `json:"id"`
	Kind               string              `json:"kind"`
	PurchaseID         string              `json:"purchase_id"`
	LeadID             *string             `json:"lead_id"`
	Lead               *WalletEntryLeadDto `json:"lead"`
	AmountPaisa        int64               `json:"amount_paisa"`
	ListPricePaisa     int64               `json:"list_price_paisa"`
	BalanceAfterPaisa  int64               `json:"balance_after_paisa"`
	AllowanceUsedAfter int                 `json:"allowance_used_after"`
	At                 time.Time           `json:"at"`
}

// ListWalletEntriesResponse is a page of the allowance statement.
type ListWalletEntriesResponse struct {
	Items      []LeadWalletEntryDto `json:"items"`
	HasMore    bool                 `json:"has_more"`
	NextCursor string               `json:"next_cursor,omitzero"`
	Sort       string               `json:"sort"`
}
