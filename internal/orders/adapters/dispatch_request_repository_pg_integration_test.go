//go:build integration

// arch-test:no-timeout-needed — per-test clone database + pgxpool conn; a handful of short tenant txs.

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
	"github.com/leadkart/leadkart-go/internal/orders/domain/order/ordertest"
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
	ref := storedToken(t, tid, o.ID())
	require.NoError(t, repo.UpdateByID(t.Context(), tid, o.ID(), func(ord *order.Order) (bool, error) {
		for _, step := range []func() error{
			func() error { return ord.RecordToken(ref, actor, nowUTC()) },
			func() error {
				return ord.Confirm(order.ConfirmInput{Actor: actor, Now: nowUTC(), ReservationRequestID: uuid.NewString()})
			},
			func() error { return ordertest.Pack(ord, actor, nowUTC()) },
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
	t.Parallel()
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
		return true, r.MarkRefused(dispatchrequest.ReasonOrderStockExpired, nowUTC())
	}))
	got, err = repo.GetByID(t.Context(), tid, req.ID())
	require.NoError(t, err)
	require.Equal(t, dispatchrequest.StatusRefused, got.Status())
	require.Equal(t, dispatchrequest.ReasonOrderStockExpired, got.Reason())
	require.NotNil(t, got.DecidedAt())

	_, err = repo.GetByID(t.Context(), tid, dispatchrequest.ID(uuid.NewString()))
	require.ErrorIs(t, err, dispatchrequest.ErrNotFound)
	_, err = repo.GetByID(t.Context(), tenant.ID(uuid.NewString()), req.ID())
	require.ErrorIs(t, err, dispatchrequest.ErrNotFound, "another company's attempt is not found")
}

// SQL-contract: the (tenant_id, id) primary key refuses a second row for an attempt (23505 mapped to ErrAlreadyExists).
func TestDispatchRequestRepository_AddTwiceConflicts(t *testing.T) {
	t.Parallel()
	pool := ordersPool(t)
	repo := adapters.NewDispatchRequestRepository(pool, pg.NewTransactor(pool))
	tid, actor := tenant.ID(uuid.NewString()), membership.ID(uuid.NewString())
	in := dispatchInput(tid, order.ID(uuid.NewString()), actor)
	first, err := dispatchrequest.NewStarted(in)
	require.NoError(t, err)
	require.NoError(t, repo.Add(t.Context(), first))
	second, err := dispatchrequest.NewRefused(in, dispatchrequest.ReasonOrderNotInvoiced)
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
	t.Parallel()
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	orders, requests := adapters.NewOrderRepository(pool, tx), adapters.NewDispatchRequestRepository(pool, tx)
	tid, actor := tenant.ID(uuid.NewString()), membership.ID(uuid.NewString())
	id := invoicedOrderIn(t, orders, tid, actor)
	cmd := command.StartDispatchCommand{
		TenantID: tid, AttemptID: dispatchrequest.ID(uuid.NewString()), OrderID: id, ConsignmentNoteID: uuid.NewString(), RequestedBy: actor,
	}

	err := command.NewStartDispatchHandler(tx, orders, requests, adapters.NewCustomerAccountRepository(pool, tx), adapters.NewGateFacts(pool, tx), failingEnqueuer{}, nowUTC).Handle(t.Context(), cmd)
	require.ErrorContains(t, err, "injected")

	got, err := orders.GetByID(t.Context(), tid, id)
	require.NoError(t, err)
	require.Equal(t, order.StateInvoiced, got.State(), "the order is not locked")
	_, err = requests.GetByID(t.Context(), tid, cmd.AttemptID)
	require.ErrorIs(t, err, dispatchrequest.ErrNotFound, "no ledger row")

	// And with the outbox it all commits: the order dispatching, the row started, the answer in the outbox.
	require.NoError(t, command.NewStartDispatchHandler(tx, orders, requests, adapters.NewCustomerAccountRepository(pool, tx), adapters.NewGateFacts(pool, tx), adapters.NewOutboxEnqueuer(), nowUTC).Handle(t.Context(), cmd))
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

// SQL-contract: the refused row passes the decision CHECK (reason set, decided_at set), the order goes back to invoiced through the state CHECK, and a second delivery is answered from the row.
func TestDispatchRequest_ReverseAgainstPostgres(t *testing.T) {
	t.Parallel()
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	orders, requests := adapters.NewOrderRepository(pool, tx), adapters.NewDispatchRequestRepository(pool, tx)
	tid, actor := tenant.ID(uuid.NewString()), membership.ID(uuid.NewString())
	id := invoicedOrderIn(t, orders, tid, actor)
	outbox := adapters.NewOutboxEnqueuer()
	cmd := command.StartDispatchCommand{
		TenantID: tid, AttemptID: dispatchrequest.ID(uuid.NewString()), OrderID: id, ConsignmentNoteID: uuid.NewString(), RequestedBy: actor,
	}
	require.NoError(t, command.NewStartDispatchHandler(tx, orders, requests, adapters.NewCustomerAccountRepository(pool, tx), adapters.NewGateFacts(pool, tx), outbox, nowUTC).Handle(t.Context(), cmd))

	rev := command.ReverseDispatchCommand{TenantID: tid, AttemptID: cmd.AttemptID, Reason: dispatchrequest.ReasonOrderStockExpired}
	reverse := command.NewReverseDispatchHandler(tx, orders, requests, outbox, nowUTC)
	require.NoError(t, reverse.Handle(t.Context(), rev))
	require.NoError(t, reverse.Handle(t.Context(), rev), "a second delivery is answered from the ledger")

	got, err := orders.GetByID(t.Context(), tid, id)
	require.NoError(t, err)
	require.Equal(t, order.StateInvoiced, got.State())
	row, err := requests.GetByID(t.Context(), tid, cmd.AttemptID)
	require.NoError(t, err)
	require.Equal(t, dispatchrequest.StatusRefused, row.Status())
	require.Equal(t, dispatchrequest.ReasonOrderStockExpired, row.Reason())
	require.NotNil(t, row.DecidedAt())

	// the order can be dispatched again by a new attempt
	again := cmd
	again.AttemptID = dispatchrequest.ID(uuid.NewString())
	require.NoError(t, command.NewStartDispatchHandler(tx, orders, requests, adapters.NewCustomerAccountRepository(pool, tx), adapters.NewGateFacts(pool, tx), outbox, nowUTC).Handle(t.Context(), again))
	got, _ = orders.GetByID(t.Context(), tid, id)
	require.Equal(t, order.StateDispatching, got.State())
}
