package query_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pagination/bindtest"
	"github.com/leadkart/leadkart-go/internal/platform/app/query"
	"github.com/leadkart/leadkart-go/internal/platform/domain/platformlead"
)

type fakeCatalogue struct {
	rows  []query.CatalogueLead
	tiers []query.TierView
}

func (f fakeCatalogue) ListCatalogue(_ context.Context, _ listquery.Sort, _ query.CatalogueFilter, _ pagination.Cursor, limit int) ([]query.CatalogueLead, error) {
	return f.rows[:min(limit, len(f.rows))], nil
}

func (f fakeCatalogue) GetCatalogueLead(_ context.Context, id platformlead.ID) (query.CatalogueLeadDetail, error) {
	for _, r := range f.rows {
		if r.ID == id.String() {
			return query.CatalogueLeadDetail{CatalogueLead: r}, nil
		}
	}
	return query.CatalogueLeadDetail{}, platformlead.ErrNotFound
}

func (f fakeCatalogue) ListTiers(context.Context) ([]query.TierView, error) { return f.tiers, nil }

// Each sort's page ends in a cursor of its own key and of the catalogue's list, standing on its last row.
func TestListCatalogue_CursorsFollowTheSortAndAreBoundToTheList(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	rows := []query.CatalogueLead{
		{ID: "11111111-1111-7111-8111-111111111111", SaleLimit: 6, PurchaseCount: 4, LastVerifiedAt: at},
		{ID: "22222222-2222-7222-8222-222222222222", SaleLimit: 6, PurchaseCount: 2, LastVerifiedAt: at.Add(-time.Hour)},
	}
	h := query.NewListCatalogueHandler(fakeCatalogue{rows: rows})
	for _, tc := range []struct {
		sort listquery.Sort
		kind pagination.ValueKind
	}{
		{listquery.Sort{Key: query.SortLastVerifiedAt, Dir: listquery.Desc}, pagination.ValueTime},
		{listquery.Sort{Key: query.SortPurchaseCount, Dir: listquery.Desc}, pagination.ValueNum},
		{listquery.Sort{Key: query.SortSlotsLeft, Dir: listquery.Asc}, pagination.ValueNum},
	} {
		page, err := h.Handle(t.Context(), query.ListCatalogueQuery{Sort: tc.sort, PageSize: 1})
		require.NoError(t, err)
		require.Len(t, page.Items, 1)
		require.True(t, page.HasMore)
		c := bindtest.OpensFor(t, page.NextCursor, pagination.BindPlatform(pagination.ListPlatformCatalogueLeads), tc.sort.String(), tc.kind)
		require.Equal(t, rows[0].ID, c.ID)
		_, err = pagination.DecodeFor(page.NextCursor, pagination.BindPlatform(pagination.ListPlatformContactUploads), tc.sort.String(), tc.kind)
		require.Error(t, err, "another list's cursor is refused")
		switch tc.sort.Key {
		case query.SortPurchaseCount:
			require.EqualValues(t, 4, *c.Num)
		case query.SortSlotsLeft:
			require.EqualValues(t, 2, *c.Num)
		default:
			require.Equal(t, at, c.SortValue.UTC())
		}
	}
}

func TestGetCatalogueLeadAndTiers(t *testing.T) {
	t.Parallel()
	f := fakeCatalogue{rows: []query.CatalogueLead{{ID: "11111111-1111-7111-8111-111111111111"}}, tiers: []query.TierView{{Code: "standard", DefaultSaleLimit: 6}}}
	d, err := query.NewGetCatalogueLeadHandler(f).Handle(t.Context(), query.GetCatalogueLeadQuery{LeadID: "11111111-1111-7111-8111-111111111111"})
	require.NoError(t, err)
	require.Equal(t, "11111111-1111-7111-8111-111111111111", d.ID)
	_, err = query.NewGetCatalogueLeadHandler(f).Handle(t.Context(), query.GetCatalogueLeadQuery{LeadID: "x"})
	require.ErrorIs(t, err, platformlead.ErrNotFound)
	tiers, err := query.NewGetTiersHandler(f).Handle(t.Context(), query.TiersQuery{})
	require.NoError(t, err)
	require.Len(t, tiers, 1)
}
