package command_test

import (
	"github.com/leadkart/leadkart-go/internal/crm/domain/webenquiry/webenquirytest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead/crmleadtest"
	"github.com/leadkart/leadkart-go/internal/crm/domain/leadsettings"
	"github.com/leadkart/leadkart-go/internal/crm/domain/webenquiry"
)

func submission() webenquiry.Submission {
	return webenquiry.Submission{Name: "Asha", Phone: "+919812345678", City: "Pune", Pincode: "411001", Message: "Price list", Consent: true}
}

func TestSubmitWebEnquiry_ANewPhoneBecomesAnUnassignedWebsiteLead(t *testing.T) {
	t.Parallel()
	leads, enquiries := newFakeLeads(), &webenquirytest.FakeRepository{}
	settings, _ := settingsWithField(t, true)
	h := command.NewSubmitWebEnquiryHandler(settings, leads, leads, enquiries, crmleadtest.InlineTenantUoW{}, fixedTime, newTestLeadID, newID)
	key := settings.ByTenant[testTenantID].WebFormKey()

	require.NoError(t, h.Handle(t.Context(), command.SubmitWebEnquiryCommand{FormKey: key, Submission: submission()}))
	require.Len(t, leads.ByID, 1)
	require.Len(t, enquiries.Added, 1)
	l := leads.ByID[enquiries.Added[0].LeadID()]
	require.Equal(t, testTenantID, l.TenantID())
	require.Equal(t, "website", l.Profile().Channel)
	require.Equal(t, crmlead.SourceManual, l.Source())
	require.Empty(t, l.AssigneeMembershipID())
	require.False(t, enquiries.Added[0].ExistingLead())

	// the same phone again: no second lead, the enquiry is kept against the first
	require.NoError(t, h.Handle(t.Context(), command.SubmitWebEnquiryCommand{FormKey: key, Submission: submission()}))
	require.Len(t, leads.ByID, 1)
	require.Len(t, enquiries.Added, 2)
	require.True(t, enquiries.Added[1].ExistingLead())
	require.Equal(t, enquiries.Added[0].LeadID(), enquiries.Added[1].LeadID())
}

func TestSubmitWebEnquiry_RefusesAnUnknownKeyAndABadForm(t *testing.T) {
	t.Parallel()
	leads, enquiries := newFakeLeads(), &webenquirytest.FakeRepository{}
	settings, _ := settingsWithField(t, true)
	h := command.NewSubmitWebEnquiryHandler(settings, leads, leads, enquiries, crmleadtest.InlineTenantUoW{}, fixedTime, newTestLeadID, newID)

	err := h.Handle(t.Context(), command.SubmitWebEnquiryCommand{FormKey: newID(), Submission: submission()})
	require.ErrorIs(t, err, leadsettings.ErrNotFound)

	bad := submission()
	bad.Consent = false
	err = h.Handle(t.Context(), command.SubmitWebEnquiryCommand{FormKey: settings.ByTenant[testTenantID].WebFormKey(), Submission: bad})
	require.ErrorIs(t, err, webenquiry.ErrInvalid)
	require.Empty(t, leads.ByID)
	require.Empty(t, enquiries.Added)
}
