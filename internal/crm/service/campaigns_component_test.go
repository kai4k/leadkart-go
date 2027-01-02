//go:build integration

// arch-test:no-timeout-needed — every request runs on t.Context().

package service_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/permission"
	crmports "github.com/leadkart/leadkart-go/internal/crm/ports"
)

// PBI-74: the company switches its enquiry form on, a stranger fills it in, and the lead it opens is tagged,
// worked in a campaign and counted in the campaign's results.
func TestComponent_WebEnquiryBecomesACampaignTarget(t *testing.T) {
	t.Parallel()
	s := newStack(t)
	admin := s.team.member("")
	rep := s.team.member(admin)
	p := permission.IdentityPermissions.Crm
	tok := s.token(admin, p.Leads.Read, p.Leads.ReadAll, p.Leads.Manage, p.LeadSettings.Manage, p.Campaigns.Manage)
	repTok := s.token(rep, p.Leads.Read, p.Leads.Manage)

	set := crmports.SetLeadSettingsRequest{
		MatureAfterDays: 60, WebFormEnabled: true, WebFormTitle: "Ask for our price list",
		CustomFields: []crmports.CustomFieldDto{{Label: "Shop size", Active: true}},
	}
	s.call(t, repTok, http.MethodPut, "/api/v1/crm/lead-settings", set, http.StatusForbidden, nil)
	var settings crmports.LeadSettingsDto
	s.call(t, tok, http.MethodPut, "/api/v1/crm/lead-settings", set, http.StatusOK, &settings)
	if settings.MatureAfterDays != 60 || settings.WebForm.Key == "" || len(settings.CustomFields) != 1 || settings.Version != 1 {
		t.Fatalf("settings = %+v", settings)
	}

	// no token: the form is public
	form := "/api/v1/crm/web-forms/" + settings.WebForm.Key
	var shown crmports.WebFormDto
	s.call(t, "", http.MethodGet, form, nil, http.StatusOK, &shown)
	if shown.Title != set.WebFormTitle {
		t.Fatalf("title = %q", shown.Title)
	}
	enquiry := crmports.WebEnquiryRequest{ContactName: "Asha Pharma", Phone: "+919829011111", Pincode: "302001", Message: "prices please", Consent: true}
	unagreed := enquiry
	unagreed.Consent = false
	s.call(t, "", http.MethodPost, form+"/enquiries", unagreed, http.StatusUnprocessableEntity, nil)
	s.call(t, "", http.MethodPost, form+"/enquiries", map[string]any{"contact_name": "A", "assignee": rep}, http.StatusBadRequest, nil)
	unknown := "/api/v1/crm/web-forms/" + uuid.NewString()
	s.call(t, "", http.MethodGet, unknown, nil, http.StatusNotFound, nil)
	s.call(t, "", http.MethodGet, "/api/v1/crm/web-forms/nonsense", nil, http.StatusNotFound, nil)
	s.call(t, "", http.MethodPost, unknown+"/enquiries", enquiry, http.StatusNotFound, nil)
	s.call(t, "", http.MethodPost, form+"/enquiries", enquiry, http.StatusNoContent, nil)
	s.call(t, "", http.MethodPost, form+"/enquiries", enquiry, http.StatusNoContent, nil)

	var enquiries crmports.ListWebEnquiriesResponse
	s.call(t, tok, http.MethodGet, "/api/v1/crm/web-enquiries", nil, http.StatusOK, &enquiries)
	if len(enquiries.Items) != 2 || !enquiries.Items[0].ExistingLead || enquiries.Items[1].ExistingLead {
		t.Fatalf("enquiries = %+v, want the second on the first's lead", enquiries.Items)
	}
	leads := s.leads(t, tok)
	if len(leads) != 1 || leads[0].Channel != "website" || leads[0].AssigneeMembershipID != "" {
		t.Fatalf("leads = %+v, want one unassigned website lead", leads)
	}
	lead := "/api/v1/crm/leads/" + leads[0].ID

	s.call(t, tok, http.MethodPatch, lead, map[string]any{"custom_fields": map[string]string{uuid.NewString(): "x"}}, http.StatusUnprocessableEntity, nil)
	var got crmports.LeadDto
	s.call(t, tok, http.MethodPatch, lead, map[string]any{
		"tags": []string{" VIP ", "vip"}, "custom_fields": map[string]string{settings.CustomFields[0].ID: "large"},
	}, http.StatusOK, &got)
	if !slices.Equal(got.Tags, []string{"vip"}) || got.CustomFields[settings.CustomFields[0].ID] != "large" {
		t.Fatalf("tags=%v custom=%v", got.Tags, got.CustomFields)
	}
	var tagged crmports.ListLeadsResponse
	s.call(t, tok, http.MethodGet, "/api/v1/crm/leads?tag=VIP", nil, http.StatusOK, &tagged)
	var untagged crmports.ListLeadsResponse
	s.call(t, tok, http.MethodGet, "/api/v1/crm/leads?tag=none", nil, http.StatusOK, &untagged)
	if len(tagged.Items) != 1 || len(untagged.Items) != 0 {
		t.Fatalf("tag filter: %d and %d, want 1 and 0", len(tagged.Items), len(untagged.Items))
	}

	s.call(t, repTok, http.MethodPost, "/api/v1/crm/campaigns", crmports.CreateCampaignRequest{Name: "Diwali"}, http.StatusForbidden, nil)
	var created crmports.CreateCampaignResponse
	s.call(t, tok, http.MethodPost, "/api/v1/crm/campaigns", crmports.CreateCampaignRequest{Name: "Diwali"}, http.StatusCreated, &created)
	campaign := "/api/v1/crm/campaigns/" + created.ID
	var added crmports.AddCampaignLeadsResponse
	s.call(t, tok, http.MethodPost, campaign+"/leads", crmports.AddCampaignLeadsRequest{LeadIDs: []string{leads[0].ID}}, http.StatusOK, &added)
	if added.Added != 1 {
		t.Fatalf("added = %d", added.Added)
	}
	s.call(t, tok, http.MethodPost, lead+"/calls", crmports.LogCallRequest{Outcome: "connected"}, http.StatusCreated, nil)

	var detail crmports.CampaignDetailDto
	s.call(t, tok, http.MethodGet, campaign, nil, http.StatusOK, &detail)
	if detail.Results != (crmports.CampaignResultsDto{Targets: 1, Called: 1}) {
		t.Fatalf("results = %+v", detail.Results)
	}
	var targets crmports.ListCampaignLeadsResponse
	s.call(t, tok, http.MethodGet, campaign+"/leads", nil, http.StatusOK, &targets)
	if len(targets.Items) != 1 || !targets.Items[0].Called || targets.Items[0].LeadID != leads[0].ID {
		t.Fatalf("targets = %+v", targets.Items)
	}
	s.call(t, tok, http.MethodGet, "/api/v1/crm/campaigns/"+uuid.NewString(), nil, http.StatusNotFound, nil)
	s.call(t, tok, http.MethodPost, campaign+"/close", nil, http.StatusNoContent, nil)
	s.call(t, tok, http.MethodPost, campaign+"/leads", crmports.AddCampaignLeadsRequest{LeadIDs: []string{leads[0].ID}}, http.StatusConflict, nil)
	var all crmports.ListCampaignsResponse
	s.call(t, tok, http.MethodGet, "/api/v1/crm/campaigns", nil, http.StatusOK, &all)
	if len(all.Items) != 1 || all.Items[0].ClosedAt.IsZero() {
		t.Fatalf("campaigns = %+v", all.Items)
	}
}
