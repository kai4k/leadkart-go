//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; the racers run
// millisecond row-locked UPDATEs, total wall time well under a second.

// arch-test:parallel-safe — concurrency is INTERNAL to the test (goroutines
// against one fresh tenant); the test itself stays serial like every other
// integration test in this package.

package adapters_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/pgtest"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
)

// TestInvoiceNumberAllocator_ConcurrentAllocationsAreUniqueAndGapless races N
// goroutines × M allocations against ONE (tenant, fy, kind) counter — the
// invariant gapless numbering depends on: the sequence row's row lock
// serialises increments, so the N*M results are exactly 1..N*M with no
// duplicate and no gap. Mirrors the inventory stock-contention precedent
// (log_stock_movement_contention_integration_test.go).
func TestInvoiceNumberAllocator_ConcurrentAllocationsAreUniqueAndGapless(t *testing.T) {
	const (
		racers     = 8
		perRacer   = 5
		totalAlloc = racers * perRacer
	)
	tx := pg.NewTransactor(ordersPool(t))
	alloc := adapters.NewInvoiceNumberAllocator(ordersPool(t))
	tid := tenant.ID(uuid.NewString())
	at := time.Date(2026, time.June, 1, 6, 30, 0, 0, time.UTC)

	results := make(chan int64, totalAlloc)
	errs := make(chan error, totalAlloc)
	testCtx := t.Context()
	var wg sync.WaitGroup
	for r := 0; r < racers; r++ {
		wg.Go(func() {
			for i := 0; i < perRacer; i++ {
				ctx := tenancy.WithID(testCtx, tenancy.ID(tid.String()))
				err := tx.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
					n, aerr := alloc.Allocate(ctx, tid, at, invoicenumber.KindInvoice)
					if aerr != nil {
						return aerr
					}
					results <- n.Seq()
					return nil
				})
				if err != nil {
					errs <- err
				}
			}
		})
	}
	wg.Wait()
	close(results)
	close(errs)

	for err := range errs {
		t.Fatalf("concurrent allocate: %v", err)
	}
	seen := make(map[int64]bool, totalAlloc)
	var maxSeq int64
	for seq := range results {
		require.False(t, seen[seq], "duplicate sequence %d allocated", seq)
		seen[seq] = true
		if seq > maxSeq {
			maxSeq = seq
		}
	}
	require.Len(t, seen, totalAlloc)
	require.Equal(t, int64(totalAlloc), maxSeq, "max allocated seq must equal total count — no gaps under contention")
}

// TestInvoiceNumberAllocator_ThePrefixIsReadAfterTheCounterLock pins review m3: a prefix change never
// interleaves. Tx A waits on the counter row B holds; the company's prefix changes meanwhile; when B
// commits, A's number (the next serial) prints the new prefix, never the one it could have read before
// it waited: INV/…/00001 then TAX/…/00002, never TAX then INV.
func TestInvoiceNumberAllocator_ThePrefixIsReadAfterTheCounterLock(t *testing.T) {
	pool := ordersPool(t)
	tx := pg.NewTransactor(pool)
	alloc := adapters.NewInvoiceNumberAllocator(pool)
	replica := adapters.NewPolicyReplicaRepository(pool, tx)
	tid := tenant.ID(uuid.NewString())
	ctx := tenancy.WithID(t.Context(), tenancy.ID(tid.String()))
	at := time.Date(2026, time.June, 1, 6, 30, 0, 0, time.UTC)
	p := commercepolicy.Default()
	_, err := replica.StoreIfNewer(t.Context(), tid, commercepolicy.Versioned{Version: 1, Policy: p})
	require.NoError(t, err)

	holder, release := make(chan uint32, 1), make(chan struct{})
	var releaseOnce sync.Once
	free := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(free) // a failed assertion below still lets B end
	bDone := make(chan error, 1)
	go func() {
		bDone <- tx.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
			n, aerr := alloc.Allocate(ctx, tid, at, invoicenumber.KindInvoice)
			if aerr != nil {
				return aerr
			}
			if n.String() != "INV/26-27/00001" {
				t.Errorf("B printed %s, want INV/26-27/00001", n)
			}
			bTx, _ := pg.TxFromContext(ctx)
			holder <- bTx.Conn().PgConn().PID()
			<-release // hold the counter row until A waits on it
			return nil
		})
	}()
	pid := <-holder

	type answer struct {
		n   invoicenumber.Number
		err error
	}
	aDone, aProceeded := make(chan answer, 1), make(chan struct{})
	go func() {
		var got invoicenumber.Number
		err := tx.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
			n, aerr := alloc.Allocate(ctx, tid, at, invoicenumber.KindInvoice)
			got = n
			return aerr
		})
		close(aProceeded)
		aDone <- answer{got, err}
	}()
	// A is queued on B's counter row lock (Postgres reports it waiting on B's pid).
	require.NoError(t, pgtest.RequireQueued(t.Context(), sharedPG.OwnerDSN(t), "%invoice_number_sequences%", pid, aProceeded))

	p.Doc.InvoicePrefix = "TAX"
	stored, err := replica.StoreIfNewer(t.Context(), tid, commercepolicy.Versioned{Version: 2, Policy: p})
	require.NoError(t, err)
	require.True(t, stored)
	free()
	require.NoError(t, <-bDone)

	a := <-aDone
	require.NoError(t, a.err)
	require.Equal(t, "TAX/26-27/00002", a.n.String(), "the next serial prints the prefix in force when it was taken")
}
