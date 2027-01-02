package ports

import "time"

// ----- Lead settings ---------------------------------------------------------

// CustomFieldDto is a field the company keeps on its leads; a new one is sent without an id.
type CustomFieldDto struct {
	ID     string `json:"id,omitzero"`
	Label  string `json:"label"`
	Active bool   `json:"active"`
}

// WebFormSettingsDto is the company's public enquiry form; Key is its address, absent while it is off.
type WebFormSettingsDto struct {
	Enabled bool   `json:"enabled"`
	Key     string `json:"key,omitzero"`
	Title   string `json:"title,omitzero"`
}

// LeadSettingsDto is the body of GET and PUT /api/v1/crm/lead-settings; version 0 is a company that never saved any.
type LeadSettingsDto struct {
	MatureAfterDays       int                `json:"mature_after_days"`
	WebForm               WebFormSettingsDto `json:"web_form"`
	CustomFields          []CustomFieldDto   `json:"custom_fields"`
	Version               int                `json:"version"`
	UpdatedAt             time.Time          `json:"updated_at,omitzero"`
	UpdatedByMembershipID string             `json:"updated_by_membership_id,omitzero"`
}

// SetLeadSettingsRequest replaces the settings; every custom field the company has must be sent.
type SetLeadSettingsRequest struct {
	MatureAfterDays int              `json:"mature_after_days"`
	WebFormEnabled  bool             `json:"web_form_enabled"`
	WebFormTitle    string           `json:"web_form_title"`
	CustomFields    []CustomFieldDto `json:"custom_fields"`
}

// ----- Public enquiry form ---------------------------------------------------

// WebFormDto is all a stranger learns from a form's address: its heading.
type WebFormDto struct {
	Title string `json:"title"`
}

// WebEnquiryRequest is the body for POST /api/v1/crm/web-forms/{formKey}/enquiries.
type WebEnquiryRequest struct {
	ContactName string `json:"contact_name"`
	Phone       string `json:"phone"`
	City        string `json:"city,omitzero"`
	Pincode     string `json:"pincode"`
	Message     string `json:"message,omitzero"`
	Consent     bool   `json:"consent"`
}

// WebEnquiryDto is one row of GET /api/v1/crm/web-enquiries.
type WebEnquiryDto struct {
	ID          string `json:"id"`
	LeadID      string `json:"lead_id"`
	ContactName string `json:"contact_name"`
	Phone       string `json:"phone"`
	City        string `json:"city,omitzero"`
	Pincode     string `json:"pincode"`
	Message     string `json:"message,omitzero"`
	// ExistingLead is true when the company already held the phone.
	ExistingLead bool      `json:"existing_lead"`
	ReceivedAt   time.Time `json:"received_at"`
}

// ListWebEnquiriesResponse is a page of enquiries, newest first.
type ListWebEnquiriesResponse struct {
	Items      []WebEnquiryDto `json:"items"`
	HasMore    bool            `json:"has_more"`
	NextCursor string          `json:"next_cursor,omitzero"`
}

// ----- Campaigns -------------------------------------------------------------

// CreateCampaignRequest is the body for POST /api/v1/crm/campaigns.
type CreateCampaignRequest struct {
	Name string `json:"name"`
}

// CreateCampaignResponse names the new campaign.
type CreateCampaignResponse struct {
	ID string `json:"id"`
}

// CampaignDto is a campaign; closed_at is absent while it is open.
type CampaignDto struct {
	ID                    string    `json:"id"`
	Name                  string    `json:"name"`
	CreatedByMembershipID string    `json:"created_by_membership_id"`
	CreatedAt             time.Time `json:"created_at"`
	ClosedAt              time.Time `json:"closed_at,omitzero"`
}

// CampaignResultsDto is what became of the leads since each was added.
type CampaignResultsDto struct {
	Targets   int `json:"targets"`
	Called    int `json:"called"`
	Converted int `json:"converted"`
	Lost      int `json:"lost"`
}

// CampaignDetailDto is the body of GET /api/v1/crm/campaigns/{campaignId}.
type CampaignDetailDto struct {
	CampaignDto
	Results CampaignResultsDto `json:"results"`
}

// ListCampaignsResponse is a page of campaigns, newest first.
type ListCampaignsResponse struct {
	Items      []CampaignDto `json:"items"`
	HasMore    bool          `json:"has_more"`
	NextCursor string        `json:"next_cursor,omitzero"`
}

// AddCampaignLeadsRequest puts leads on a campaign's list.
type AddCampaignLeadsRequest struct {
	LeadIDs []string `json:"lead_ids"`
}

// AddCampaignLeadsResponse counts the leads that were new to the list.
type AddCampaignLeadsResponse struct {
	Added int `json:"added"`
}

// CampaignLeadDto is one lead of a campaign.
type CampaignLeadDto struct {
	LeadID      string    `json:"lead_id"`
	ContactName string    `json:"contact_name"`
	PhoneE164   string    `json:"phone_e164,omitzero"`
	City        string    `json:"city,omitzero"`
	Stage       string    `json:"stage"`
	AddedAt     time.Time `json:"added_at"`
	Called      bool      `json:"called"`
}

// ListCampaignLeadsResponse is a page of a campaign's leads.
type ListCampaignLeadsResponse struct {
	Items      []CampaignLeadDto `json:"items"`
	HasMore    bool              `json:"has_more"`
	NextCursor string            `json:"next_cursor,omitzero"`
}
