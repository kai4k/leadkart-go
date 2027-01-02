//go:build integration

// arch-test:no-timeout-needed — short tenant-scoped transactions on the per-test clone database.

package adapters_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
)

// A wrong refund is reversed by a second row, once; its bank reference can then be recorded again, once.
func TestPaymentRepository_ReversedRefund(t *testing.T) {
	t.Parallel()
	repo := adapters.NewPaymentRepository(ordersPool(t), pg.NewTransactor(ordersPool(t)))
	tid := tenancy.ID(uuid.NewString())
	actor := memberid.ID(uuid.NewString())
	orderID := newApprovedOrder(t, adapters.NewOrderRepository(ordersPool(t), pg.NewTransactor(ordersPool(t))), tid, actor).ID()
	ref := "UTR-" + uuid.NewString()
	refund := func() *payment.Payment {
		p, err := payment.New(payment.NewInput{ID: payment.ID(uuid.NewString()), TenantID: tid, OrderID: orderID,
			Kind: payment.KindRefund, Method: payment.MethodUPI, AmountPaise: 25000, ExternalReference: ref,
			ReceivedAt: nowUTC(), RecordedAt: nowUTC(), RecordedByMembership: actor})
		require.NoError(t, err)
		return p
	}
	reverse := func(of *payment.Payment) *payment.Payment {
		p, err := payment.NewReversal(of, payment.ReversalInput{ID: payment.ID(uuid.NewString()), Reason: "never paid out to them", By: actor, At: nowUTC()})
		require.NoError(t, err)
		return p
	}
	ctx := tenancy.WithID(t.Context(), tid)

	for range 2 { // twice: the reference is free again after every reversal
		wrong := refund()
		require.NoError(t, repo.Add(ctx, wrong))
		require.ErrorIs(t, repo.Add(ctx, refund()), payment.ErrAlreadyExistsForExternalReference)
		undo := reverse(wrong)
		require.NoError(t, repo.Add(ctx, undo))
		require.ErrorIs(t, repo.Add(ctx, reverse(wrong)), payment.ErrAlreadyReversed)
		got, err := repo.GetByID(ctx, tid, undo.ID())
		require.NoError(t, err)
		require.Equal(t, payment.KindRefundReversal, got.Kind())
		require.Equal(t, wrong.ID(), got.ReversesPaymentID())
	}
	list, err := repo.ListByOrder(ctx, tid, orderID)
	require.NoError(t, err)
	require.Len(t, list, 4)
	require.Zero(t, payment.NetPaise(list))
}
