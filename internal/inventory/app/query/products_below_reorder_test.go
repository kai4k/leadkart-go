package query_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
)

func TestProductsBelowReorder_PassesTheCompanyDayAndLimitToTheRead(t *testing.T) {
	t.Parallel()
	f := &factsFake{low: []query.LowStockProduct{{ProductID: "p1", ProductName: "A", OnHand: 2, ReorderLevel: 10}}}
	today := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	got, err := query.NewProductsBelowReorderHandler(f).Handle(t.Context(), query.ProductsBelowReorderQuery{TenantID: "t1", Today: today, Limit: 20})
	require.NoError(t, err)
	require.Equal(t, f.low, got)
	require.Equal(t, today, f.today, "the company's day reaches the read, which counts sellable units on it")
	require.Equal(t, 20, f.limit)
	_, err = query.NewProductsBelowReorderHandler(f).Handle(t.Context(), query.ProductsBelowReorderQuery{TenantID: "t1", Today: today, Limit: 0})
	require.Error(t, err)
}
