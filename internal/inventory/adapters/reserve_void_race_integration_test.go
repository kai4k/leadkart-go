//go:build integration

// arch-test:no-timeout-needed — per-test clone database; RequireQueued bounds the one wait, and the holder is released.

package adapters_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/app/command"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockrequest"
)

// holdingTx runs a handler's transaction for real, then reports its backend and keeps it open (its locks held) until
// release closes. It is the reserve's unit of work (WithinTx) and the reopen release's (WithinTenantTx).
type holdingTx struct {
	tx      *pg.Transactor
	holder  chan<- uint32
	release <-chan struct{}
}

func (u holdingTx) hold(fn func(ctx context.Context) error) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		if err := fn(ctx); err != nil {
			return err
		}
		tx, ok := pg.TxFromContext(ctx)
		if !ok {
			return errors.New("holdingTx: no transaction on the context")
		}
		u.holder <- tx.Conn().PgConn().PID()
		select { // a test that dies first cancels ctx, which rolls the transaction back
		case <-u.release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (u holdingTx) WithinTx(ctx context.Context, scope pg.TxScope, fn func(ctx context.Context) error) error {
	return u.tx.WithinTx(ctx, scope, u.hold(fn))
}

func (u holdingTx) WithinTenantTx(ctx context.Context, tenantID tenancy.ID, fn func(ctx context.Context) error) error {
	return u.tx.WithinTenantTx(ctx, tenantID, u.hold(fn))
}

// stockRequestsWait is the statement a writer queues on: the insert of the request's key into the ledger.
const stockRequestsWait = "%inventory.stock_requests%"

// Task 8 review minor 4, on a real Postgres (F6): the confirm's reserve and the reopen's void of the same reservation
// request run at once. Each inserts the request's key first in its transaction, before any batch lock, so the second
// queues on the key and neither deadlocks; the documented outcomes hold whichever holds the key first:
//
//   - the reserve holds r1: the void queues, fails on the key once the reserve commits, and its delivery is retried; the
//     retry finds r1 done and releases the reserve's hold;
//   - the void holds r1: the reserve queues, fails on the key once the void commits, reads r1 again and answers Voided,
//     holding nothing.
func TestReserveAgainstTheReopenVoid_QueueOnTheRequestKey(t *testing.T) {
	t.Parallel()
	// arch-test:serial — each subtest holds a transaction open
	t.Run("the reserve holds the request: the void queues, then its retry releases the hold", func(t *testing.T) {
		rig := newReservationRig(t)
		p, b := rig.seedStockedBatch(t, 100)
		orderID, r1, l1 := uuid.New(), uuid.New(), uuid.New()
		holder, release := make(chan uint32, 1), make(chan struct{})
		reserveDone := make(chan error, 1)
		go func() {
			_, err := command.NewReserveOrderStockHandler(holdingTx{tx: rig.tx, holder: holder, release: release}, rig.batches,
				rig.movements, rig.movements, rig.requests, rig.enq, rig.policy, rig.clk, rig.newMID).
				Handle(rig.ctx, command.ReserveOrderStockCommand{RequestID: r1, TenantID: rig.tid, OrderID: orderID.String(),
					ActorMembershipID: rig.actor, Lines: []command.ReserveLine{{ProductID: p.ID(), Quantity: 10}}})
			reserveDone <- err
		}()
		var pid uint32
		select {
		case pid = <-holder:
		case err := <-reserveDone:
			t.Fatalf("the reserve ended before holding its request: %v", err)
		}
		reopen := command.ReleaseReopenedOrderStockCommand{TenantID: rig.tid, OrderID: orderID, ReleaseRequestID: l1, ReservationRequestID: r1, Actor: rig.actor}
		proceeded, voidDone := make(chan struct{}), make(chan error, 1)
		go func() {
			err := rig.reopened.Handle(rig.ctx, reopen)
			close(proceeded)
			voidDone <- err
		}()
		queued := pgtest.RequireQueued(rig.ctx, sharedPG.OwnerDSN(t), stockRequestsWait, pid, proceeded)
		close(release)
		require.NoError(t, <-reserveDone)
		voidErr := <-voidDone
		require.NoError(t, queued, "the void must queue behind the reserve on the request's key")
		require.ErrorIs(t, voidErr, stockrequest.ErrAlreadyDecided, "the void meets the committed reserve: its delivery is retried")
		require.EqualValues(t, 10, rig.reserved(t, b), "the reserve held its stock")

		require.NoError(t, rig.reopened.Handle(rig.ctx, reopen), "the retried delivery")
		require.Zero(t, rig.reserved(t, b), "the retry finds r1 done and releases its hold")
		done, err := rig.requests.GetByID(rig.ctx, rig.tid, stockrequest.ID(r1.String()))
		require.NoError(t, err)
		require.Equal(t, stockrequest.OutcomeDone, done.Outcome())
	})

	// arch-test:serial — as the first subtest: one held transaction at a time keeps the queue watch unambiguous
	t.Run("the void holds the request: the reserve queues, then answers Voided", func(t *testing.T) {
		rig := newReservationRig(t)
		p, b := rig.seedStockedBatch(t, 100)
		orderID, r1, l1 := uuid.New(), uuid.New(), uuid.New()
		holder, release := make(chan uint32, 1), make(chan struct{})
		voidDone := make(chan error, 1)
		go func() {
			voidDone <- command.NewReleaseReopenedOrderStockHandler(holdingTx{tx: rig.tx, holder: holder, release: release}, rig.requests,
				rig.batches, rig.movements, rig.movements, rig.enq, rig.clk, rig.newMID).
				Handle(rig.ctx, command.ReleaseReopenedOrderStockCommand{TenantID: rig.tid, OrderID: orderID, ReleaseRequestID: l1,
					ReservationRequestID: r1, Actor: rig.actor})
		}()
		var pid uint32
		select {
		case pid = <-holder:
		case err := <-voidDone:
			t.Fatalf("the void ended before holding the request: %v", err)
		}
		proceeded, reserveDone := make(chan struct{}), make(chan command.ReserveOrderStockResult, 1)
		reserveErr := make(chan error, 1)
		go func() {
			res, err := rig.reserve.Handle(rig.ctx, command.ReserveOrderStockCommand{RequestID: r1, TenantID: rig.tid, OrderID: orderID.String(),
				ActorMembershipID: rig.actor, Lines: []command.ReserveLine{{ProductID: p.ID(), Quantity: 10}}})
			close(proceeded)
			reserveDone <- res
			reserveErr <- err
		}()
		queued := pgtest.RequireQueued(rig.ctx, sharedPG.OwnerDSN(t), stockRequestsWait, pid, proceeded)
		close(release)
		require.NoError(t, <-voidDone)
		res, err := <-reserveDone, <-reserveErr
		require.NoError(t, queued, "the reserve must queue behind the void on the request's key")
		require.NoError(t, err)
		require.True(t, res.Voided, "the reserve reads the void and moves nothing")
		require.Zero(t, rig.reserved(t, b))
	})
}
