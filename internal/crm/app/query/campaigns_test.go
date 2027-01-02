package query_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/campaign"
)

type noCampaigns struct{}

func (noCampaigns) GetByID(context.Context, tenancy.ID, campaign.ID) (*campaign.Campaign, error) {
	return nil, campaign.ErrNotFound
}

func (noCampaigns) ListPage(context.Context, tenancy.ID, pagination.Cursor, int) (pagination.Page[*campaign.Campaign], error) {
	return pagination.Page[*campaign.Campaign]{}, nil
}

func (noCampaigns) Results(context.Context, tenancy.ID, campaign.ID) (query.CampaignResults, error) {
	panic("results of a campaign that is not there")
}

func (noCampaigns) LeadsPage(context.Context, tenancy.ID, campaign.ID, pagination.Cursor, int) (pagination.Page[query.CampaignLead], error) {
	panic("leads of a campaign that is not there")
}

func TestCampaignReads_AnUnknownCampaignIsNotFound(t *testing.T) {
	t.Parallel()
	h := query.NewCampaigns(noCampaigns{}, noCampaigns{})
	_, err := h.Get(t.Context(), testTenantID, "x")
	require.ErrorIs(t, err, campaign.ErrNotFound)
	_, err = h.Leads(t.Context(), testTenantID, "x", pagination.Cursor{}, 10)
	require.ErrorIs(t, err, campaign.ErrNotFound)
}
