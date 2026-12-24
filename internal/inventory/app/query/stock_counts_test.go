package query_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockcount"
)

type countsFake struct{ view query.StockCountView }

func (f countsFake) Get(context.Context, tenancy.ID, stockcount.ID) (query.StockCountView, error) {
	v := f.view
	v.Lines = append([]query.StockCountLineView(nil), v.Lines...)
	return v, nil
}

func (countsFake) List(context.Context, tenancy.ID, stockcount.State, pagination.Cursor, int) ([]query.StockCountView, error) {
	return nil, nil
}

func (countsFake) MemberNames(context.Context, tenancy.ID, []string) (map[string]string, error) {
	return map[string]string{"starter": "Asha"}, nil
}

func TestStockCounts_FlagsMovementOnAnUnclosedCountOnly(t *testing.T) {
	t.Parallel()
	ten := int64(10)
	f := countsFake{view: query.StockCountView{ID: "c1", State: "open", StartedBy: "starter", Lines: []query.StockCountLineView{
		{OnHand: 8, SystemQty: &ten}, {OnHand: 10, SystemQty: &ten}, {OnHand: 8},
	}}}
	moved := func(v query.StockCountView) []bool {
		return []bool{v.Lines[0].Moved, v.Lines[1].Moved, v.Lines[2].Moved}
	}

	open, err := query.NewGetStockCountHandler(f, f).Handle(t.Context(), query.GetStockCountQuery{TenantID: "t1", ID: "c1"})
	require.NoError(t, err)
	require.Equal(t, []bool{true, false, false}, moved(open))
	require.Equal(t, "Asha", open.StartedByName)

	f.view.State = "posted"
	posted, err := query.NewGetStockCountHandler(f, f).Handle(t.Context(), query.GetStockCountQuery{TenantID: "t1", ID: "c1"})
	require.NoError(t, err)
	require.Equal(t, []bool{false, false, false}, moved(posted))

	list := query.NewListStockCountsHandler(f, f)
	page, err := list.Handle(t.Context(), query.ListStockCountsQuery{TenantID: "t1"})
	require.NoError(t, err)
	require.NotNil(t, page.Items)
	_, err = list.Handle(t.Context(), query.ListStockCountsQuery{TenantID: "t1", State: "gone"})
	require.ErrorIs(t, err, stockcount.ErrInvalid)
}
