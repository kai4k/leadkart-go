package query_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
)

type fakeLedger struct {
	exists  bool
	rows    []query.ProductMovementView
	err     error
	gotType batch.MovementType
	gotLim  int
	listed  bool
}

func (f *fakeLedger) ProductExists(context.Context, tenancy.ID, product.ID) (bool, error) {
	return f.exists, f.err
}

func (f *fakeLedger) ListProductMovements(_ context.Context, _ tenancy.ID, _ product.ID, t batch.MovementType, _ pagination.Cursor, limit int) ([]query.ProductMovementView, error) {
	f.listed, f.gotType, f.gotLim = true, t, limit
	return f.rows, f.err
}

func ledgerRows(n int) []query.ProductMovementView {
	out := make([]query.ProductMovementView, n)
	for i := range out {
		out[i] = query.ProductMovementView{
			MovementView: query.MovementView{ID: fmt.Sprintf("m-%d", i), OccurredAt: fixedNow.Add(-time.Duration(i) * time.Minute)},
			BatchNumber:  "LOT-1",
		}
	}
	return out
}

// C-5: a page of the product's ledger peeks one extra row for has_more, and a missing product is told
// apart from an empty ledger.
func TestListProductMovements_PagesAndTellsAMissingProductApart(t *testing.T) {
	t.Parallel()
	r := &fakeLedger{exists: true, rows: ledgerRows(3)}
	page, err := query.NewListProductMovementsPageHandler(r, undone{}).Handle(t.Context(), query.ListProductMovementsPageQuery{TenantID: "t", ProductID: "p", PageSize: 2, Type: batch.MovementInbound})
	require.NoError(t, err)
	require.Equal(t, 3, r.gotLim)
	require.Equal(t, batch.MovementInbound, r.gotType)
	require.Len(t, page.Items, 2)
	require.True(t, page.HasMore)
	require.Equal(t, "LOT-1", page.Items[0].BatchNumber)

	missing := &fakeLedger{exists: false}
	_, err = query.NewListProductMovementsPageHandler(missing, undone{}).Handle(t.Context(), query.ListProductMovementsPageQuery{TenantID: "t", ProductID: "p"})
	require.ErrorIs(t, err, product.ErrNotFound)
	require.False(t, missing.listed, "no ledger read for a product the company does not have")

	empty := &fakeLedger{exists: true}
	page, err = query.NewListProductMovementsPageHandler(empty, undone{}).Handle(t.Context(), query.ListProductMovementsPageQuery{TenantID: "t", ProductID: "p"})
	require.NoError(t, err)
	require.NotNil(t, page.Items)
	require.Empty(t, page.Items)
}

func TestListProductMovements_UnknownTypeAndReaderFailure(t *testing.T) {
	t.Parallel()
	_, err := query.NewListProductMovementsPageHandler(&fakeLedger{exists: true}, undone{}).Handle(t.Context(), query.ListProductMovementsPageQuery{TenantID: "t", ProductID: "p", Type: "teleport"})
	require.ErrorIs(t, err, stockmovement.ErrInvalid)
	boom := errors.New("db down")
	_, err = query.NewListProductMovementsPageHandler(&fakeLedger{exists: true, err: boom}, undone{}).Handle(t.Context(), query.ListProductMovementsPageQuery{TenantID: "t", ProductID: "p"})
	require.ErrorIs(t, err, boom)
}
