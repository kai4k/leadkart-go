//go:build integration

// arch-test:no-timeout-needed — shared pgtest container + pgxpool conn; a handful of short tenant txs.

package adapters_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/app/command"
	"github.com/leadkart/leadkart-go/internal/orders/domain/dispatchrequest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

func dispatchInput(tid tenant.ID, orderID order.ID, actor membership.ID) dispatchrequest.Input {
	return dispatchrequest.Input{
		ID: dispatchrequest.ID(uuid.NewString()), TenantID: tid, OrderID: orderID, ConsignmentNoteID: uuid.NewString(),
		Items:       []dispatchrequest.Item{{ProductID: uuid.NewString(), Quantity: 10}},
		RequestedBy: actor, Now: nowUTC(),
	}
}

// invoicedOrderIn stores an order walked to invoiced.
func invoicedOrderIn(t *testing.T, repo *adapters.OrderRepository, tid tenant.ID, actor membership.ID) order.ID {
	t.Helper()
	o := newApprovedOrder(t, repo, tid, actor)
	require.NoError(t, repo.UpdateByID(t.Context(), tid, o.ID(), func(ord *order.Order) (bool, error) {
		for _, step := range []func() error{
			func() error { return ord.RecordTokenPayment(actor, nowUTC()) },
			func() error { return ord.Confirm(actor, nowUTC()) },
			func() error { return ord.MarkPacked(actor, nowUTC()) },
			func() error { return ord.AttachInvoice(uuid.NewString(), actor, nowUTC()) },
		} {
			if err := step(); err != nil {
				return false, err
			}
		}
		return true, nil
	}))
	return o.ID()
}

// SQL-contract: the JSONB items round-trip, the row-locked UpdateByID, and the (tenant, id) primary key scoping a read to its company.
func TestDispatchRequestRepository_RoundTripAndUpdate(t *testing.T) {
	pool := ordersPool(t)
	repo := adapters.NewDispatchRequestRepository(pool, pg.NewTransactor(pool))
	tid, actor := tenant.ID(uuid.NewString()), membership.ID(uuid.NewString())
	req, err := dispatchrequest.NewStarted(dispatchInput(tid, order.ID(uuid.NewString()), actor))
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), req))

	got, err := repo.GetByID(t.Context(), tid, req.ID())
	require.NoError(t, err)
	require.Equal(t, dispatchrequest.StatusStarted, got.Status())
	require.Equal(t, req.Items(), got.Items())
	require.Nil(t, got.DecidedAt())

	require.NoError(t, repo.UpdateByID(t.Context(), tid, req.ID(), func(r *dispatchrequest.Request) (bool, error) {
		return true, r.MarkRefused("order_stock_expired", nowUTC())
	}))
	got, err = repo.GetByID(t.Context(), tid, req.ID())
	require.NoError(t, err)
	require.Equal(t, dispatchrequest.StatusRefused, got.Status())
	require.Equal(t, "order_stock_expired", got.Reason())
	require.NotNil(t, got.DecidedAt())

	_, err = repo.GetByID(t.Context(), tid, dispatchrequest.ID(uuid.NewString()))
	require.ErrorIs(t, err, dispatchrequest.ErrNotFound)
	_, err = repo.GetByID(t.Context(), tenant.ID(uuid.NewString()), req.ID())
	require.ErrorIs(t, err, dispatchrequest.ErrNotFound, "another company's attempt is not found")
}

// SQL-contract: the (tenant_id, id) primary key refuses a second row for an attempt (23505 mapped to ErrAlreadyExists).
func TestDispatchRequestRepository_AddTwiceConflicts(t *testing.T) {
	pool := ordersPool(t)
	repo := adapters.NewDispatchRequestRepository(pool, pg.NewTransactor(pool))
	tid, actor := tenant.ID(uuid.NewString()), membership.ID(uuid.NewString())
	in := dispatchInput(tid, order.ID(uuid.NewString()), actor)
	first, err := dispatchrequest.NewStarted(in)
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), first))
	second, err := dispatchrequest.NewRefused(in, "order_not_invoiced")
	require.NoError(t, err)

	require.ErrorIs(t, repo.Add(t.Context(), second), dispatchrequest.ErrAlreadyExists)

	got, err := repo.GetByID(t.Context(), tid, in.ID)
	require.NoError(t, err)
	require.Equal(t, dispatchrequest.StatusStarted, got.Status(), "the first decision stands")
}

// failingEnqueuer fails the answer, after the order and the ledger were written.
type failingEnqueuer struct{}

func (failingEnqueuer) EnqueueInTx(context.Context, ...integrationevents.Event) error {
	return errors.New("injected: outbox write failed")
}

// The start is atomic: the order's lock, the ledger row and the answer commit together. A failure after the
// order update leaves neither the row nor the state.
// SQL-contract: the order update, the ledger insert and the outbox rows share one transaction; the state CHECK admits dispatching.
func TestDispatchRequest_StartIsAtomicWithTheOrder(t *testing.T) {
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	orders, requests := adapters.NewOrderRepository(pool, tx), adapters.NewDispatchRequestRepository(pool, tx)
	tid, actor := tenant.ID(uuid.NewString()), membership.ID(uuid.NewString())
	id := invoicedOrderIn(t, orders, tid, actor)
	cmd := command.StartDispatchCommand{
		TenantID: tid, AttemptID: dispatchrequest.ID(uuid.NewString()), OrderID: id, ConsignmentNoteID: uuid.NewString(), RequestedBy: actor,
	}

	err := command.NewStartDispatchHandler(tx, orders, requests, failingEnqueuer{}, nowUTC).Handle(t.Context(), cmd)
	require.ErrorContains(t, err, "injected")

	got, err := orders.GetByID(t.Context(), tid, id)
	require.NoError(t, err)
	require.Equal(t, order.StateInvoiced, got.State(), "the order is not locked")
	_, err = requests.GetByID(t.Context(), tid, cmd.AttemptID)
	require.ErrorIs(t, err, dispatchrequest.ErrNotFound, "no ledger row")

	// And with the outbox it all commits: the order dispatching, the row started, the answer in the outbox.
	require.NoError(t, command.NewStartDispatchHandler(tx, orders, requests, adapters.NewOutboxEnqueuer(), nowUTC).Handle(t.Context(), cmd))
	got, err = orders.GetByID(t.Context(), tid, id)
	require.NoError(t, err)
	require.Equal(t, order.StateDispatching, got.State())
	row, err := requests.GetByID(t.Context(), tid, cmd.AttemptID)
	require.NoError(t, err)
	require.Equal(t, dispatchrequest.StatusStarted, row.Status())

	// The saga completes through the real adapters: confirm dispatches the order, the ledger follows.
	require.NoError(t, command.NewConfirmDispatchHandler(tx, orders, requests, adapters.NewOutboxEnqueuer(), nowUTC).
		Handle(t.Context(), command.ConfirmDispatchCommand{TenantID: tid, AttemptID: cmd.AttemptID}))
	got, err = orders.GetByID(t.Context(), tid, id)
	require.NoError(t, err)
	require.Equal(t, order.StateDispatched, got.State())
	require.Equal(t, cmd.ConsignmentNoteID, got.ConsignmentNoteID())
	row, err = requests.GetByID(t.Context(), tid, cmd.AttemptID)
	require.NoError(t, err)
	require.Equal(t, dispatchrequest.StatusDispatched, row.Status())
}
