//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the shared test Postgres.
// arch-test:no-synctest — a real Postgres can't be virtualised by synctest.
package adapters_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/crm/adapters"
	"github.com/leadkart/leadkart-go/internal/crm/app/command"
	"github.com/leadkart/leadkart-go/internal/crm/app/query"
	"github.com/leadkart/leadkart-go/internal/crm/domain/calllog"
	"github.com/leadkart/leadkart-go/internal/crm/domain/campaign"
	"github.com/leadkart/leadkart-go/internal/crm/domain/crmlead"
)

// A campaign takes only the company's own leads, each once, and counts what happened to them since they were added.
// SQL-contract: crm.campaign_leads adds only the company's own leads, once each, and the results query counts calls and stages since the add.
func TestCampaignRepository_AddLeadsResultsAndClose(t *testing.T) {
	t.Parallel()
	w := newManualLeadWorld(t)
	pool := crmRepoFixture(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewCampaignRepository(pool, tx)
	ctx := withTenantCtxFromString(t.Context(), w.tid.String())
	by := uuid.NewString()
	added := w.now.Add(time.Hour)

	c, err := campaign.New(campaign.ID(ids.NewV7().String()), w.tid, "Diwali", by, w.now)
	require.NoError(t, err)
	require.NoError(t, repo.Add(ctx, c))

	lead := func(phone string) crmlead.ID {
		id, err := w.create.Handle(ctx, command.CreateLeadCommand{TenantID: w.tid, Profile: handProfile(phone), CreatedByMembershipID: by})
		require.NoError(t, err)
		return id
	}
	called, converted := lead("+919876500021"), lead("+919876500022")
	n, err := repo.AddMany(ctx, w.tid, c.ID(), []crmlead.ID{called, converted, crmlead.ID(ids.NewV7().String())}, by, added)
	require.NoError(t, err)
	require.Equal(t, 2, n)
	n, err = repo.AddMany(ctx, w.tid, c.ID(), []crmlead.ID{called}, by, added)
	require.NoError(t, err)
	require.Zero(t, n)

	log, err := calllog.New(calllog.ID(ids.NewV7().String()), w.tid, called, calllog.OutcomeConnected, "", by, added.Add(time.Minute))
	require.NoError(t, err)
	require.NoError(t, adapters.NewCallLogRepository(pool, tx).Add(ctx, log))
	require.NoError(t, w.leads.UpdateByID(ctx, w.tid, converted, func(l *crmlead.CrmLead) (bool, error) {
		return true, l.Convert(by, added.Add(time.Minute))
	}))

	results, err := repo.Results(ctx, w.tid, c.ID())
	require.NoError(t, err)
	require.Equal(t, query.CampaignResults{Targets: 2, Called: 1, Converted: 1}, results)

	var seen []string
	cursor := pagination.Cursor{}
	for {
		page, err := repo.LeadsPage(ctx, w.tid, c.ID(), cursor, 1)
		require.NoError(t, err)
		for _, l := range page.Items {
			seen = append(seen, l.LeadID)
			require.Equal(t, l.LeadID == called.String(), l.Called)
			require.Equal(t, "Mahesh Agarwal", l.Name)
		}
		if !page.HasMore {
			break
		}
		cursor, err = pagination.Decode(page.NextCursor, pagination.BindTenant(pagination.ListCrmCampaignLeads, w.tid))
		require.NoError(t, err)
	}
	require.ElementsMatch(t, []string{called.String(), converted.String()}, seen)

	require.NoError(t, repo.UpdateByID(ctx, w.tid, c.ID(), func(c *campaign.Campaign) (bool, error) { return c.Close(added), nil }))
	got, err := repo.GetByID(ctx, w.tid, c.ID())
	require.NoError(t, err)
	require.ErrorIs(t, got.CanTake(), campaign.ErrClosed)
	require.Equal(t, "Diwali", got.Name())

	page, err := repo.ListPage(ctx, w.tid, pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	_, err = repo.GetByID(ctx, w.tid, campaign.ID(ids.NewV7().String()))
	require.ErrorIs(t, err, campaign.ErrNotFound)
}
