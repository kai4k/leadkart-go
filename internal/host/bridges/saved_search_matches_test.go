package bridges_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/host/bridges"
	"github.com/leadkart/leadkart-go/internal/host/listregistry"
	identityquery "github.com/leadkart/leadkart-go/internal/identity/app/query"
	"github.com/leadkart/leadkart-go/internal/identity/domain/savedview"
	notificationscommand "github.com/leadkart/leadkart-go/internal/notifications/app/command"
	platformquery "github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
	platformports "github.com/leadkart/leadkart-go/internal/platform/ports"
)

type fakeAlerting []*savedview.View

func (f fakeAlerting) ListAlerting(context.Context, string) ([]*savedview.View, error) { return f, nil }

type fakeHolding map[tenancy.ID][]memberid.ID

func (f fakeHolding) ActiveMembershipsHoldingAny(_ context.Context, t tenancy.ID, _ []string) ([]memberid.ID, error) {
	return f[t], nil
}

// fakeBrowse holds one lead in Surat's pincodes (395...).
type fakeBrowse struct{ lead string }

func (f fakeBrowse) BrowseMarketplace(_ context.Context, _ platformlead.TenantID, _ listquery.Sort, q platformquery.MarketplaceFilter, _ pagination.Cursor, _ int) ([]platformquery.MarketplaceLead, error) {
	if q.LeadID != f.lead || (len(q.PincodePrefixes) > 0 && q.PincodePrefixes[0] != "395") {
		return nil, nil
	}
	return []platformquery.MarketplaceLead{{ID: f.lead}}, nil
}

func TestSavedSearchMatches_OnlyMatchingViewsOfMembersWhoMayStillBrowse(t *testing.T) {
	t.Parallel()
	require.NoError(t, listregistry.Seal())
	tid := tenancy.ID(uuid.NewString())
	buyer, gone := memberid.ID(uuid.NewString()), memberid.ID(uuid.NewString())
	lead := uuid.NewString()
	view := func(owner memberid.ID, name, payload string) *savedview.View {
		return savedview.UnmarshalFromDB(savedview.Snapshot{ID: savedview.ID(uuid.NewString()), TenantID: tid, Owner: owner, Name: name, Payload: []byte(payload), Alerts: true})
	}
	m := bridges.NewSavedSearchMatches(
		identityquery.NewAlertingViewsHandler(fakeAlerting{
			view(buyer, "match", `{"url":{"pincode_prefix":["395"]}}`),
			view(buyer, "elsewhere", `{"url":{"pincode_prefix":["110"]}}`),
			view(buyer, "no longer valid", `{"url":{"tier":["nonsense"]}}`),
			view(gone, "left the company", `{"url":{}}`),
		}),
		identityquery.NewActiveHoldersOfHandler(fakeHolding{tid: {buyer}}),
		platformquery.NewBrowseMarketplaceHandler(fakeBrowse{lead}, time.Now),
		platformports.ParseBrowseFilter,
	)

	got, err := m.SavedSearchMatches(t.Context(), lead)
	require.NoError(t, err)
	require.Equal(t, []notificationscommand.SavedSearchMatch{{TenantID: tid, Member: buyer, Search: "match"}}, got)
}
