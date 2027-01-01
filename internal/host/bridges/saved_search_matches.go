// saved_search_matches.go — the Notifications port of the saved-search alert: Identity's alerting saved
// views, tested by Platform's own marketplace browse under each company's scope.
package bridges

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/permission"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	identityquery "github.com/leadkart/leadkart-go/internal/identity/app/query"
	notificationscommand "github.com/leadkart/leadkart-go/internal/notifications/app/command"
	platformquery "github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
)

// BrowseFilterParser reads the browse filter from a saved view's `url`; the composition root binds
// Platform's own parser.
type BrowseFilterParser func(url.Values) (platformquery.MarketplaceFilter, error)

// SavedSearchMatches binds the Notifications saved-search port to Identity and Platform.
type SavedSearchMatches struct {
	views   identityquery.AlertingViewsHandler
	holders identityquery.ActiveHoldersOfHandler
	browse  platformquery.BrowseMarketplaceHandler
	parse   BrowseFilterParser
}

// NewSavedSearchMatches wires the bridge.
func NewSavedSearchMatches(views identityquery.AlertingViewsHandler, holders identityquery.ActiveHoldersOfHandler, browse platformquery.BrowseMarketplaceHandler, parse BrowseFilterParser) SavedSearchMatches {
	return SavedSearchMatches{views: views, holders: holders, browse: browse, parse: parse}
}

// SavedSearchMatches answers the saved searches that lead matches: the owner must still be Active and
// may browse, and a lead their company bought matches nothing.
func (b SavedSearchMatches) SavedSearchMatches(ctx context.Context, leadID string) ([]notificationscommand.SavedSearchMatch, error) {
	views, err := b.views.Handle(ctx, platformquery.MarketplaceLeadsListKey)
	if err != nil {
		return nil, err
	}
	p := permission.IdentityPermissions
	browsers := map[tenancy.ID][]memberid.ID{}
	var out []notificationscommand.SavedSearchMatch
	for _, v := range views {
		tid := v.TenantID
		may, seen := browsers[tid]
		if !seen {
			if may, err = holdersOf(ctx, b.holders, tid, p.Meta.TenantAdmin, p.Marketplace.Leads.Browse); err != nil {
				return nil, fmt.Errorf("saved search matches: holders: %w", err)
			}
			browsers[tid] = may
		}
		if !slices.Contains(may, v.Owner) {
			continue
		}
		filter, ok := b.savedFilter(v.Payload)
		if !ok {
			continue // a filter the browse no longer takes matches nothing
		}
		filter.LeadID = leadID
		page, err := b.browse.Handle(ctx, platformquery.BrowseMarketplaceQuery{
			TenantID: platformlead.TenantID(tid.String()), Sort: listquery.Sort{Key: platformquery.SortLastVerifiedAt, Dir: listquery.Desc},
			Filter: filter, PageSize: 1,
		})
		if err != nil {
			return nil, fmt.Errorf("saved search matches: %w", err)
		}
		if len(page.Items) > 0 {
			out = append(out, notificationscommand.SavedSearchMatch{TenantID: tid, Member: v.Owner, Search: v.Name})
		}
	}
	return out, nil
}

// savedFilter reads the browse filter a view holds.
func (b SavedSearchMatches) savedFilter(raw []byte) (platformquery.MarketplaceFilter, bool) {
	var payload struct {
		URL url.Values `json:"url"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return platformquery.MarketplaceFilter{}, false
	}
	f, err := b.parse(payload.URL)
	return f, err == nil
}
