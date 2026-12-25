package query_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
)

type purchaseLineRows []query.PurchaseLineRow

func (r purchaseLineRows) PurchaseLines(_ context.Context, _ query.PurchaseLinesQuery, limit int) ([]query.PurchaseLineRow, error) {
	return r[:min(limit, len(r))], nil
}

func (r purchaseLineRows) CountPurchaseLines(context.Context, query.PurchaseLinesQuery, int) (int, error) {
	return len(r), nil
}

func TestPurchaseLinesHandler_SaysWhetherMoreLinesFollow(t *testing.T) {
	t.Parallel()
	h := query.NewPurchaseLinesHandler(purchaseLineRows{{Line: 1}, {Line: 2}})
	for limit, more := range map[int]bool{1: true, 2: false} {
		page, err := h.Handle(t.Context(), query.PurchaseLinesQuery{Limit: limit})
		require.NoError(t, err)
		require.Len(t, page.Items, limit)
		require.Equal(t, more, page.HasMore)
	}
}
