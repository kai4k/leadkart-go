package query_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockchange"
)

type changesFake struct{ view query.StockChangeView }

func (f changesFake) Get(context.Context, tenancy.ID, stockchange.ID) (query.StockChangeView, error) {
	return f.view, nil
}

func (f changesFake) Queue(context.Context, tenancy.ID, string, pagination.Cursor, int) ([]query.StockChangeView, error) {
	return []query.StockChangeView{f.view}, nil
}

func (f changesFake) Mine(context.Context, tenancy.ID, string, stockchange.State, pagination.Cursor, int) ([]query.StockChangeView, error) {
	return nil, nil
}

func (changesFake) RebatchSources(context.Context, tenancy.ID, string) ([]string, error) {
	return nil, nil
}

func (changesFake) MemberNames(context.Context, tenancy.ID, []string) (map[string]string, error) {
	return map[string]string{"asker": "Asha", "decider": "Dev"}, nil
}

func TestStockChanges_NamesTheMembersAndRefusesAnUnknownState(t *testing.T) {
	t.Parallel()
	f := changesFake{view: query.StockChangeView{ID: "c1", RequestedBy: "asker", DecidedBy: "decider"}}

	one, err := query.NewGetStockChangeHandler(f, f).Handle(t.Context(), query.GetStockChangeQuery{TenantID: "t1", ID: "c1"})
	require.NoError(t, err)
	require.Equal(t, [2]string{"Asha", "Dev"}, [2]string{one.RequestedByName, one.DecidedByName})

	list := query.NewListStockChangesHandler(f, f)
	queue, err := list.Handle(t.Context(), query.ListStockChangesQuery{TenantID: "t1", ToDecide: true})
	require.NoError(t, err)
	require.Len(t, queue.Items, 1)
	mine, err := list.Handle(t.Context(), query.ListStockChangesQuery{TenantID: "t1"})
	require.NoError(t, err)
	require.NotNil(t, mine.Items)
	_, err = list.Handle(t.Context(), query.ListStockChangesQuery{TenantID: "t1", State: "gone"})
	require.ErrorIs(t, err, stockchange.ErrInvalid)
}
