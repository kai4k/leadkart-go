package command_test

import (
	"github.com/leadkart/leadkart-go/internal/crm/domain/campaign/campaigntest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/domain/campaign"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead/crmleadtest"
)

func newCampaignID() campaign.ID { return campaign.ID(newID()) }

func TestCampaign_CreateAddAndClose(t *testing.T) {
	t.Parallel()
	repo := campaigntest.NewFakeRepository()
	uow := crmleadtest.InlineTenantUoW{}
	id, err := command.NewCreateCampaignHandler(repo, fixedTime, newCampaignID).Handle(t.Context(),
		command.CreateCampaignCommand{TenantID: testTenantID, Name: "Monsoon", By: creatorM})
	require.NoError(t, err)

	add := command.NewAddCampaignLeadsHandler(repo, uow, fixedTime)
	lead := newTestLeadID()
	added, err := add.Handle(t.Context(), command.AddCampaignLeadsCommand{TenantID: testTenantID, CampaignID: id, LeadIDs: []crmlead.ID{lead}, By: creatorM})
	require.NoError(t, err)
	require.Equal(t, 1, added)

	require.NoError(t, command.NewCloseCampaignHandler(repo, fixedTime).Handle(t.Context(), command.CloseCampaignCommand{TenantID: testTenantID, CampaignID: id}))
	_, err = add.Handle(t.Context(), command.AddCampaignLeadsCommand{TenantID: testTenantID, CampaignID: id, LeadIDs: []crmlead.ID{lead}, By: creatorM})
	require.ErrorIs(t, err, campaign.ErrClosed)
	require.Len(t, repo.Added, 1)
}

func TestCampaign_AnAddNamesBetweenOneAndTheMostLeads(t *testing.T) {
	t.Parallel()
	add := command.NewAddCampaignLeadsHandler(campaigntest.NewFakeRepository(), crmleadtest.InlineTenantUoW{}, fixedTime)
	for _, ids := range [][]crmlead.ID{nil, make([]crmlead.ID, campaign.MaxLeadsPerAdd+1)} {
		_, err := add.Handle(t.Context(), command.AddCampaignLeadsCommand{TenantID: testTenantID, CampaignID: newCampaignID(), LeadIDs: ids, By: creatorM})
		require.ErrorIs(t, err, campaign.ErrInvalid)
	}
}
