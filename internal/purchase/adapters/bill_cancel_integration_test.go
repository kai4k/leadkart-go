//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer, and
// RequireQueued bounds its own wait.
//
// arch-test:sql-contract — the supplier's money lock (cancel a bill against an application of credit to it).

package adapters_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/app/command"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/bill"
)

// A cancel racing an application of credit to the same bill queues on the supplier's money lock, then sees the
// settlement and is refused: a cancelled bill never holds money.
func TestCancelBill_QueuesBehindApplyCreditOnTheMoneyLock(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	ctx := t.Context()
	p, x := b.paidAdvance(5_000), b.billOwing(1, 8_000)
	cancel := command.NewCancelBillHandler(b.tx, adapters.NewSupplierMoneyLock(purchasePool(t)),
		adapters.NewBillRepository(purchasePool(t), b.tx), time.Now)

	pid, release, applied := b.holdApply(p, x, 4_000)
	proceeded, done := make(chan struct{}), make(chan error, 1)
	go func() {
		_, err := cancel.Handle(ctx, command.CancelBillCommand{TenantID: b.tid, Bill: x, Reason: "wrong invoice", Actor: b.actor})
		close(proceeded)
		done <- err
	}()
	queued := pgtest.RequireQueued(ctx, sharedPG.OwnerDSN(t), queuedOnMoneyLock, pid, proceeded)
	close(release)
	errApply, errCancel := <-applied, <-done

	require.NoError(t, queued, "the cancel must queue on the supplier's money lock")
	require.NoError(t, errApply)
	require.ErrorIs(t, errCancel, bill.ErrHasSettlements)
	require.Equal(t, int64(4_000), b.owed(x))
}
