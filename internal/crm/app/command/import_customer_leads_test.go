package command_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead/crmleadtest"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

const (
	importTenant = tenant.ID("01923400-0000-7000-8000-aaaaaaaa0001")
	importRun    = "01923400-0000-7000-8000-dddddddd0001"
	leadOne      = crmlead.ID("01923400-0000-7000-8000-eeeeeeee0001")
	leadTwo      = crmlead.ID("01923400-0000-7000-8000-eeeeeeee0002")
)

var importAt = time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)

func importLeads(leads *crmleadtest.FakeRepository) command.ImportCustomerLeadsHandler {
	return command.NewImportCustomerLeadsHandler(leads, func() time.Time { return importAt })
}

// Imported customers land as converted leads of source imported, carrying their import, with no event
// (so nothing downstream opens the 90-day follow-up a hand conversion would).
func TestImportCustomerLeads_LandConvertedAndImported(t *testing.T) {
	t.Parallel()
	leads := crmleadtest.NewFakeRepository()
	err := importLeads(leads).Handle(t.Context(), command.ImportCustomerLeadsCommand{
		TenantID: importTenant, ImportID: importRun, CreatedByMembershipID: memberA,
		Leads: []command.ImportedLead{
			{ID: leadOne, Profile: crmlead.Profile{ContactName: "Sharma Medicals", PhoneE164: "+919829012345"}},
			{ID: leadTwo, Profile: crmlead.Profile{ContactName: "Gupta Pharma"}},
		},
	})
	require.NoError(t, err)
	for _, id := range []crmlead.ID{leadOne, leadTwo} {
		l, err := leads.GetByID(t.Context(), importTenant, id)
		require.NoError(t, err)
		require.Equal(t, crmlead.StageConverted, l.Stage())
		require.Equal(t, crmlead.SourceImported, l.Source())
		require.Equal(t, importRun, l.ImportID())
		require.Empty(t, leads.EmittedEventsByLead[id])
	}
}

// LeadKart staff import inside operator scope: the lead names the operator, never a member.
func TestImportCustomerLeads_ByAnOperator(t *testing.T) {
	t.Parallel()
	leads := crmleadtest.NewFakeRepository()
	op := uuid.MustParse("01923400-0000-7000-8000-ffffffff0001")
	err := importLeads(leads).Handle(t.Context(), command.ImportCustomerLeadsCommand{
		TenantID: importTenant, ImportID: importRun, OperatorPersonID: op,
		Leads: []command.ImportedLead{{ID: leadOne, Profile: crmlead.Profile{ContactName: "Sharma Medicals"}}},
	})
	require.NoError(t, err)
	l, err := leads.GetByID(t.Context(), importTenant, leadOne)
	require.NoError(t, err)
	require.Empty(t, l.CreatedByMembershipID())
}

// A profile the lead rules refuse lands nothing: the chunk is the caller's to fail.
func TestImportCustomerLeads_ARefusedLeadLandsNone(t *testing.T) {
	t.Parallel()
	leads := crmleadtest.NewFakeRepository()
	err := importLeads(leads).Handle(t.Context(), command.ImportCustomerLeadsCommand{
		TenantID: importTenant, ImportID: importRun, CreatedByMembershipID: memberA,
		Leads: []command.ImportedLead{
			{ID: leadOne, Profile: crmlead.Profile{ContactName: "Sharma Medicals"}},
			{ID: leadTwo, Profile: crmlead.Profile{ContactName: ""}},
		},
	})
	require.ErrorIs(t, err, crmlead.ErrInvalid)
	_, err = leads.GetByID(t.Context(), importTenant, leadOne)
	require.True(t, errors.Is(err, crmlead.ErrNotFound))
}

// A phone a hand-entered lead holds is crmlead.ErrPhoneTaken, unwrapped by errors.Is.
func TestImportCustomerLeads_APhoneTakenIsErrPhoneTaken(t *testing.T) {
	t.Parallel()
	leads := crmleadtest.NewFakeRepository()
	h := importLeads(leads)
	first := command.ImportCustomerLeadsCommand{TenantID: importTenant, ImportID: importRun, CreatedByMembershipID: memberA,
		Leads: []command.ImportedLead{{ID: leadOne, Profile: crmlead.Profile{ContactName: "Sharma Medicals", PhoneE164: "+919829012345"}}}}
	require.NoError(t, h.Handle(t.Context(), first))
	second := first
	second.Leads = []command.ImportedLead{{ID: leadTwo, Profile: crmlead.Profile{ContactName: "Gupta Pharma", PhoneE164: "+919829012345"}}}
	require.ErrorIs(t, h.Handle(t.Context(), second), crmlead.ErrPhoneTaken)
}
