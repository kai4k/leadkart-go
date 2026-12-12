package dispatchrequesttest_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/dispatchrequest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/dispatchrequest/dispatchrequesttest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// The fake stores copies, as a database does: a mutation that fails, or that reports no change, is
// never visible, and a row read is not the stored value.
func TestFakeRepository_StoresCopies(t *testing.T) {
	t.Parallel()
	repo := dispatchrequesttest.NewFakeRepository()
	tid := tenant.ID(uuid.NewString())
	now := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	req, err := dispatchrequest.NewStarted(dispatchrequest.Input{
		ID: dispatchrequest.ID(uuid.NewString()), TenantID: tid, OrderID: order.ID(uuid.NewString()), ConsignmentNoteID: uuid.NewString(),
		Items: []dispatchrequest.Item{{ProductID: uuid.NewString(), Quantity: 3}}, RequestedBy: membership.ID(uuid.NewString()), Now: now,
	})
	require.NoError(t, err)
	ctx := t.Context()
	require.NoError(t, repo.Add(ctx, req))
	require.ErrorIs(t, repo.Add(ctx, req), dispatchrequest.ErrAlreadyExists)

	// the aggregate that was added is not the stored one
	require.NoError(t, req.MarkDispatched(now))
	got, _ := repo.GetByID(ctx, tid, req.ID())
	require.Equal(t, dispatchrequest.StatusStarted, got.Status())

	// a read is a copy too
	require.NoError(t, got.MarkDispatched(now))
	again, _ := repo.GetByID(ctx, tid, req.ID())
	require.Equal(t, dispatchrequest.StatusStarted, again.Status())

	// a failing mutator leaves nothing behind
	boom := errors.New("boom")
	err = repo.UpdateByID(ctx, tid, req.ID(), func(r *dispatchrequest.Request) (bool, error) {
		require.NoError(t, r.MarkDispatched(now))
		return true, boom
	})
	require.ErrorIs(t, err, boom)
	got, _ = repo.GetByID(ctx, tid, req.ID())
	require.Equal(t, dispatchrequest.StatusStarted, got.Status())

	// (false, nil) persists nothing
	require.NoError(t, repo.UpdateByID(ctx, tid, req.ID(), func(r *dispatchrequest.Request) (bool, error) {
		return false, r.MarkDispatched(now)
	}))
	got, _ = repo.GetByID(ctx, tid, req.ID())
	require.Equal(t, dispatchrequest.StatusStarted, got.Status())

	// (true, nil) persists
	require.NoError(t, repo.UpdateByID(ctx, tid, req.ID(), func(r *dispatchrequest.Request) (bool, error) {
		return true, r.MarkDispatched(now)
	}))
	got, _ = repo.GetByID(ctx, tid, req.ID())
	require.Equal(t, dispatchrequest.StatusDispatched, got.Status())

}
