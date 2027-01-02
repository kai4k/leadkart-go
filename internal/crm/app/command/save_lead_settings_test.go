package command_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead/crmleadtest"
	"github.com/leadkart/leadkart-go/internal/crm/domain/leadsettings"
	"github.com/leadkart/leadkart-go/internal/crm/domain/leadsettings/leadsettingstest"
)

func newID() string { return ids.NewV7().String() }

// settingsWithField is a company whose web form is on and that keeps one custom field; it answers the settings and the field id.
func settingsWithField(t *testing.T, active bool) (*leadsettingstest.FakeRepository, string) {
	t.Helper()
	repo := leadsettingstest.NewFakeRepository()
	h := command.NewSaveLeadSettingsHandler(repo, newID, fixedTime)
	in := leadsettings.Input{MatureAfterDays: 60, WebFormEnabled: true, WebFormTitle: "Ask us", CustomFields: []leadsettings.CustomField{{Label: "Shop", Active: true}}}
	require.NoError(t, h.Handle(t.Context(), command.SaveLeadSettingsCommand{TenantID: testTenantID, By: creatorM, Input: in}))
	field := repo.ByTenant[testTenantID].CustomFields()[0]
	if !active {
		field.Active, in.CustomFields = false, []leadsettings.CustomField{field}
		in.CustomFields[0].Active = false
		require.NoError(t, h.Handle(t.Context(), command.SaveLeadSettingsCommand{TenantID: testTenantID, By: creatorM, Input: in}))
	}
	return repo, field.ID
}

func TestSaveLeadSettings_WritesTheFirstSetAndThenReplacesIt(t *testing.T) {
	t.Parallel()
	repo, field := settingsWithField(t, false)
	s := repo.ByTenant[testTenantID]
	require.Equal(t, 2, s.Version())
	require.Equal(t, field, s.CustomFields()[0].ID)
	require.False(t, s.CustomFields()[0].Active)
}

func TestSaveLeadSettings_ARefusedSetWritesNothing(t *testing.T) {
	t.Parallel()
	repo := leadsettingstest.NewFakeRepository()
	err := command.NewSaveLeadSettingsHandler(repo, newID, fixedTime).Handle(t.Context(),
		command.SaveLeadSettingsCommand{TenantID: testTenantID, By: creatorM, Input: leadsettings.Input{MatureAfterDays: 0}})
	require.ErrorIs(t, err, leadsettings.ErrInvalid)
	require.Empty(t, repo.ByTenant)
}

func TestCreateLead_ACustomValueForAFieldTheCompanyDoesNotKeepIsRefused(t *testing.T) {
	t.Parallel()
	leads, history := newFakeLeads(), newFakeHistory()
	settings, field := settingsWithField(t, true)
	h := newCreateLeadWith(leads, history, settings)
	p := manualProfile()
	p.CustomFields = map[string]string{newID(): "x"}
	_, err := h.Handle(t.Context(), command.CreateLeadCommand{TenantID: testTenantID, Profile: p, CreatedByMembershipID: creatorM})
	require.ErrorIs(t, err, leadsettings.ErrInvalid)
	require.Empty(t, leads.ByID)

	p.CustomFields = map[string]string{field: "Shop 4"}
	id, err := h.Handle(t.Context(), command.CreateLeadCommand{TenantID: testTenantID, Profile: p, CreatedByMembershipID: creatorM})
	require.NoError(t, err)
	require.Equal(t, "Shop 4", leads.ByID[id].Profile().CustomFields[field])
}

func TestUpdateLeadProfile_AValueForATurnedOffFieldIsRefusedButClearingItIsNot(t *testing.T) {
	t.Parallel()
	leads := newFakeLeads()
	settings, field := settingsWithField(t, false)
	id := seedLead(t, leads)
	h := command.NewUpdateLeadProfileHandler(leads, leads, settings, crmleadtest.InlineTenantUoW{}, fixedTime)
	set := func(v string) error {
		return h.Handle(t.Context(), command.UpdateLeadProfileCommand{TenantID: testTenantID, LeadID: id, ChangedByMembershipID: creatorM,
			Patch: crmlead.ProfilePatch{CustomFields: &map[string]string{field: v}}})
	}
	require.ErrorIs(t, set("x"), leadsettings.ErrInvalid)
	require.NoError(t, set(""))
}
