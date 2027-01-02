//go:build integration

// arch-test:no-timeout-needed — per-test clone database; a few short tenant-scoped txs.

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
)

// A backorder is a second order from the same quotation, and the order it was cut from keeps its new lines and totals.
//
// SQL-contract: backorder and reduction columns round trip; cut lines and totals are updated
func TestOrderRepository_KeepsAShortOrderSplitAndReduced(t *testing.T) {
	t.Parallel()
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewOrderRepository(pool, tx)
	tid := tenancy.ID(uuid.NewString())
	ctx := tenancy.WithID(t.Context(), tid)
	actor := memberid.ID(uuid.NewString())
	now := func() time.Time { return time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC) }
	handler := command.NewApplyShortageChoiceHandler(tx, repo, adapters.NewDocumentNumberAllocator(pool), quotationtest.Policy{},
		func() order.ID { return order.ID(uuid.NewString()) }, uuid.NewString, now)
	seeded := time.Duration(0)
	short := func() *order.Order {
		seeded += time.Microsecond // seedOrderAt numbers an order by its time
		o := seedOrderAt(t, repo, tid, uuid.NewString(), now().Add(seeded))
		require.NoError(t, repo.UpdateByID(ctx, tid, o.ID(), func(o *order.Order) (bool, error) {
			request := uuid.NewString()
			if err := o.Confirm(order.ConfirmInput{Actor: actor, Now: now(), ReservationRequestID: request}); err != nil {
				return false, err
			}
			line := o.ConfirmedPerProduct()[0]
			require.True(t, o.StockShort(request, []order.Shortfall{{ProductID: line.ProductID, RequestedQuantity: line.Quantity, AvailableQuantity: 1}}, nil, now()))
			return true, nil
		}))
		got, err := repo.GetByID(ctx, tid, o.ID())
		require.NoError(t, err)
		return got
	}
	apply := func(id order.ID, choice, reason string) command.ApplyShortageChoiceResult {
		res, err := handler.Handle(ctx, command.ApplyShortageChoiceCommand{TenantID: tid, OrderID: id, Choice: choice, Reason: reason, By: actor})
		require.NoError(t, err)
		return res
	}
	reload := func(ctx context.Context, id order.ID) *order.Order {
		o, err := repo.GetByID(ctx, tid, id)
		require.NoError(t, err)
		return o
	}

	split := short()
	res := apply(split.ID(), commercepolicy.ShortagePartialBackord, "")
	parent, child := reload(ctx, split.ID()), reload(ctx, res.BackorderID)
	require.Equal(t, split.ID(), child.BackorderOf())
	require.Equal(t, order.StockShort, child.StockState())
	require.NotEmpty(t, child.StockShortfalls())
	require.Less(t, parent.GrandTotalPaise(), split.GrandTotalPaise())
	require.NotZero(t, child.GrandTotalPaise())
	require.Equal(t, order.StockAwaiting, parent.StockState())
	backorders, err := repo.BackordersOf(ctx, tid, split.ID())
	require.NoError(t, err)
	require.Len(t, backorders, 1)
	require.Equal(t, res.BackorderID.String(), backorders[0].ID)
	require.NotEmpty(t, backorders[0].NumberDisplay)

	reduced := short()
	apply(reduced.ID(), commercepolicy.ShortagePartialReduce, "batch delayed")
	got := reload(ctx, reduced.ID())
	by, reason, at := got.Reduction()
	require.Equal(t, actor, by)
	require.Equal(t, "batch delayed", reason)
	require.NotNil(t, at)
	require.Equal(t, int32(1), got.ConfirmedItems()[0].Quantity)

	refused := short()
	apply(refused.ID(), commercepolicy.ShortageRefuse, "")
	require.Equal(t, order.StateQuotationApproved, reload(ctx, refused.ID()).State())
	require.Equal(t, order.ReopenReasonShortStock, reload(ctx, refused.ID()).StockReleaseAsk().Reason)
}
