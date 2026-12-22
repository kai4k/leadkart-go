//go:build integration

// arch-test:no-timeout-needed — per-test clone database; RequireQueued bounds the one wait, and the holder is released.

package adapters_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/dispatch/adapters"
	"github.com/leadkart/leadkart-go/internal/dispatch/app/command"
	"github.com/leadkart/leadkart-go/internal/dispatch/domain/consignmentnote"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// holdingUoW runs fn in a real transaction, then reports the transaction's backend and keeps it open (its locks held)
// until release closes.
type holdingUoW struct {
	tx      *pg.Transactor
	holder  chan<- uint32
	release <-chan struct{}
}

func (u holdingUoW) WithinTx(ctx context.Context, scope pg.TxScope, fn func(ctx context.Context) error) error {
	return u.tx.WithinTx(ctx, scope, func(ctx context.Context) error {
		if err := fn(ctx); err != nil {
			return err
		}
		tx, ok := pg.TxFromContext(ctx)
		if !ok {
			return errors.New("holdingUoW: no transaction on the context")
		}
		u.holder <- tx.Conn().PgConn().PID()
		select { // a test that dies first cancels ctx, which rolls the transaction back
		case <-u.release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
}

// Apply credit plan 2 T8 (F7), on a real Postgres: the reopen record keeps the later reopen, answers false for an order
// never reopened, and refuses to run outside a transaction (it is read and written under the order's note lock), as the
// lock itself does.
func TestOrderReopenRepository_KeepsTheLaterReopen(t *testing.T) {
	t.Parallel()
	pool := dispatchPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewOrderReopenRepository(pool)
	tid, by := tenant.ID(ids.NewV7().String()), membership.ID(ids.NewV7().String())
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid))
	order, never := consignmentnote.OrderID(ids.NewV7().String()), consignmentnote.OrderID(ids.NewV7().String())
	t1, t2 := nowUTC(), nowUTC().Add(time.Hour)

	require.NoError(t, tx.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		if err := repo.Add(ctx, tid, order, t2, by); err != nil {
			return err
		}
		return repo.Add(ctx, tid, order, t1, by) // older: kept out
	}))
	require.NoError(t, tx.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		at, ok, err := repo.GetByOrderID(ctx, tid, order)
		require.NoError(t, err)
		require.True(t, ok)
		require.True(t, at.Equal(t2), "the later reopen is kept: %s", at)
		_, ok, err = repo.GetByOrderID(ctx, tid, never)
		require.NoError(t, err)
		require.False(t, ok)
		return nil
	}))
	_, _, err := repo.GetByOrderID(ctx, tid, order)
	require.Error(t, err, "outside a transaction the order's note lock guards nothing")
	require.Error(t, adapters.NewOrderNotesLocker(pool).LockOrderNotes(ctx, tid, order), "outside a transaction the lock would serialise nothing")
}

// Apply credit plan 2 T8 review minor 3, on a real Postgres: the cancel record keeps the first cancel of an order, answers
// false for an order never cancelled, and refuses to run outside a transaction (it is read under the order's note lock).
func TestOrderCancellationRepository_KeepsTheFirstCancel(t *testing.T) {
	t.Parallel()
	pool := dispatchPool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewOrderCancellationRepository(pool)
	tid, by := tenant.ID(ids.NewV7().String()), membership.ID(ids.NewV7().String())
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid))
	order, never := consignmentnote.OrderID(ids.NewV7().String()), consignmentnote.OrderID(ids.NewV7().String())
	first := consignmentnote.OrderCancellation{Reason: "customer left", By: by, At: nowUTC()}

	require.NoError(t, tx.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		if err := repo.Add(ctx, tid, order, first); err != nil {
			return err
		}
		return repo.Add(ctx, tid, order, consignmentnote.OrderCancellation{Reason: "again", By: by, At: nowUTC().Add(time.Hour)}) // kept out
	}))
	require.NoError(t, tx.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		got, ok, err := repo.GetByOrderID(ctx, tid, order)
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, first.Reason, got.Reason)
		require.Equal(t, by, got.By)
		require.True(t, got.At.Equal(first.At), "the first cancel is kept: %s", got.At)
		_, ok, err = repo.GetByOrderID(ctx, tid, never)
		require.NoError(t, err)
		require.False(t, ok)
		return nil
	}))
	_, _, err := repo.GetByOrderID(ctx, tid, order)
	require.Error(t, err, "outside a transaction the order's note lock guards nothing")
}

// F7, the interleaving the order lock exists for: the reopen's withdraw records the reopen (no note yet) and is still
// open when the first pack's create arrives. The create queues on the order's note lock, and once the withdraw commits it
// sees the reopen and lands its older pack's note withdrawn, never pending for an order back at quotation.
func TestOrderReopen_TheFirstPacksCreateQueuesBehindTheWithdrawAndLandsWithdrawn(t *testing.T) {
	t.Parallel()
	pool := dispatchPool(t)
	tx := pg.NewTransactor(pool)
	notes, reopens, lock := adapters.NewConsignmentNoteRepository(pool, tx), adapters.NewOrderReopenRepository(pool), adapters.NewOrderNotesLocker(pool)
	tid, by := tenant.ID(ids.NewV7().String()), membership.ID(ids.NewV7().String())
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid))
	order := consignmentnote.OrderID(ids.NewV7().String())
	packedAt, reopenedAt := nowUTC().Add(-time.Hour), nowUTC()

	holder, release := make(chan uint32, 1), make(chan struct{})
	withdrawDone := make(chan error, 1)
	go func() {
		_, err := command.NewWithdrawForReopenHandler(holdingUoW{tx: tx, holder: holder, release: release}, notes, lock, reopens).
			Handle(ctx, command.WithdrawForReopenCommand{TenantID: tid, OrderID: order, ReopenedAt: reopenedAt, By: by})
		withdrawDone <- err
	}()
	var pid uint32
	select {
	case pid = <-holder:
	case err := <-withdrawDone:
		t.Fatalf("the withdraw ended before holding the order's lock: %v", err)
	}
	proceeded, createDone := make(chan struct{}), make(chan error, 1)
	go func() {
		_, err := command.NewCreateConsignmentNoteHandler(tx, notes, lock, reopens, adapters.NewOrderCancellationRepository(pool), nowUTC, func() consignmentnote.ID { return consignmentnote.ID(ids.NewV7().String()) }).
			Handle(ctx, command.CreateConsignmentNoteCommand{TenantID: tid, OrderID: order, CustomerLeadID: consignmentnote.LeadID(ids.NewV7().String()),
				CarrierName: "BlueDart", BoxCount: 1, WeightGrams: 500, CreatedByMembershipID: by, RulesJudgedAt: packedAt, PackedAt: packedAt})
		close(proceeded)
		createDone <- err
	}()
	queued := pgtest.RequireQueued(ctx, sharedPG.OwnerDSN(t), "%dispatch.order_notes:%", pid, proceeded)
	close(release)
	require.NoError(t, <-withdrawDone)
	require.NoError(t, <-createDone)
	require.NoError(t, queued, "the create must queue behind the withdraw on the order's note lock")

	cn, err := notes.GetByOrderID(ctx, tid, order)
	require.NoError(t, err)
	require.Equal(t, consignmentnote.StatusWithdrawn, cn.Status())
	require.True(t, cn.WithdrawnAt().Equal(reopenedAt))
	require.True(t, cn.PackedAt().Equal(packedAt))
}
