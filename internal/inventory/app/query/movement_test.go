package query_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/app/policytest"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
)

// undone is the movements already reversed, or with a reversal waiting for approval.
type undone map[string]bool

func (u undone) UndoneMovements(context.Context, tenancy.ID, []string) (map[string]bool, error) {
	return u, nil
}

// registerRows answers the register with fixed rows.
type registerRows []query.MovementRegisterView

func (r registerRows) ListRegister(context.Context, tenancy.ID, query.MovementRegisterFilter, listquery.Sort, pagination.Cursor, int) (query.MovementRegisterScan, error) {
	return query.MovementRegisterScan{Rows: r}, nil
}

func reversibleRow(id string) query.MovementView {
	return query.MovementView{ID: id, OccurredAt: fixedNow, Reversible: true}
}

func TestLedgers_OfferNoReversalOfAnUndoneMovement(t *testing.T) {
	t.Parallel()
	correctable := func() *stockmovement.Movement {
		return stockmovement.UnmarshalFromDB(stockmovement.Snapshot{
			ID: stockmovement.ID(newTenantID(t)), Type: batch.MovementInbound, Quantity: 5, OccurredAt: fixedNow, Correctable: true,
		})
	}
	open, done := correctable(), correctable()
	want := map[string]bool{open.ID().String(): true, done.ID().String(): false}
	undoneOnes := undone{done.ID().String(): true}

	repo := &fakeMovementRepo{
		listPage: pagination.Page[*stockmovement.Movement]{Items: []*stockmovement.Movement{open, done}},
		undone:   undoneOnes,
	}
	batchPage, err := query.NewListBatchMovementsPageHandler(repo).Handle(t.Context(), query.ListBatchMovementsPageQuery{TenantID: "t", BatchID: "b"})
	require.NoError(t, err)

	rows := []query.ProductMovementView{
		{MovementView: reversibleRow(open.ID().String())}, {MovementView: reversibleRow(done.ID().String())},
	}
	productPage, err := query.NewListProductMovementsPageHandler(&fakeLedger{exists: true, rows: rows}, undoneOnes).
		Handle(t.Context(), query.ListProductMovementsPageQuery{TenantID: "t", ProductID: "p"})
	require.NoError(t, err)

	register := registerRows{{MovementView: reversibleRow(open.ID().String())}, {MovementView: reversibleRow(done.ID().String())}}
	registerPage, err := query.NewListMovementRegisterHandler(register, undoneOnes, policytest.Default()).
		Handle(t.Context(), query.ListMovementRegisterQuery{TenantID: "t", Sort: listquery.Sort{Key: "occurred", Dir: listquery.Desc}})
	require.NoError(t, err)

	got := map[string]map[string]bool{"batch": {}, "product": {}, "register": {}}
	for _, v := range batchPage.Items {
		got["batch"][v.ID] = v.Reversible
	}
	for _, v := range productPage.Items {
		got["product"][v.ID] = v.Reversible
	}
	for _, v := range registerPage.Items {
		got["register"][v.ID] = v.Reversible
	}
	require.Equal(t, map[string]map[string]bool{"batch": want, "product": want, "register": want}, got)
}
