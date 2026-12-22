//go:build integration

// arch-test:no-timeout-needed — shared pgtest container + pgxpool conn; the allocator runs one
// millisecond upsert inside short UoW txs.
// arch-test:parallel-safe — the racers of TestDocumentNumberAllocator_ConcurrentCreatesAreUniqueAndGapFree
// are INTERNAL goroutines against one fresh tenant; the test itself stays serial.

package adapters_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/adapters"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber"
)

// docSeq hands the fixtures that build orders and quotations directly a sequence value of their own:
// (tenant, number_seq) is unique, and several fixtures share a tenant.
var docSeq atomic.Int64

func nextDocSeq() int64 { return docSeq.Add(1) }

func allocateDoc(t *testing.T, tx *pg.Transactor, tid tenant.ID, kind documentnumber.Kind) int64 {
	t.Helper()
	alloc := adapters.NewDocumentNumberAllocator(sharedPG.Pool(t))
	var got int64
	require.NoError(t, tx.WithinTx(tenantCtx(t, tid), pg.TxScopeTenant, func(ctx context.Context) error {
		n, err := alloc.Allocate(ctx, tid, kind)
		got = n
		return err
	}))
	return got
}

// LB-8: each (company, kind) counts from 1 on its own.
func TestDocumentNumberAllocator_CountsPerCompanyAndKind(t *testing.T) {
	tx := pg.NewTransactor(ordersPool(t))
	tid, other := tenant.ID(uuid.NewString()), tenant.ID(uuid.NewString())

	require.EqualValues(t, 1, allocateDoc(t, tx, tid, documentnumber.KindQuotation))
	require.EqualValues(t, 2, allocateDoc(t, tx, tid, documentnumber.KindQuotation))
	require.EqualValues(t, 1, allocateDoc(t, tx, tid, documentnumber.KindSalesOrder), "a sales order has its own counter")
	require.EqualValues(t, 1, allocateDoc(t, tx, other, documentnumber.KindQuotation), "another company has its own")
	require.EqualValues(t, 3, allocateDoc(t, tx, tid, documentnumber.KindQuotation))
}

// Every document kind the domain knows is a kind the database takes: two branches each re-created
// document_number_sequences_kind_check with their own kind (write_off, deposit_slip); the last
// migration holds the union (integration 2026-11-30).
func TestDocumentNumberAllocator_EveryKindIsCounted(t *testing.T) {
	tx := pg.NewTransactor(ordersPool(t))
	tid := tenant.ID(uuid.NewString())
	for _, k := range []documentnumber.Kind{
		documentnumber.KindQuotation, documentnumber.KindSalesOrder, documentnumber.KindWriteOff, documentnumber.KindDepositSlip,
	} {
		require.True(t, k.IsValid())
		require.EqualValues(t, 1, allocateDoc(t, tx, tid, k), "kind %s counts from 1", k)
	}
}

// The gap-free guarantee: a transaction that allocates and then fails hands its number back, so the next
// document takes it and the sequence has no hole.
func TestDocumentNumberAllocator_ARolledBackCreateGivesItsNumberBack(t *testing.T) {
	tx := pg.NewTransactor(ordersPool(t))
	alloc := adapters.NewDocumentNumberAllocator(sharedPG.Pool(t))
	tid := tenant.ID(uuid.NewString())

	require.EqualValues(t, 1, allocateDoc(t, tx, tid, documentnumber.KindQuotation))
	boom := errors.New("the quotation insert failed")
	err := tx.WithinTx(tenantCtx(t, tid), pg.TxScopeTenant, func(ctx context.Context) error {
		n, aerr := alloc.Allocate(ctx, tid, documentnumber.KindQuotation)
		require.NoError(t, aerr)
		require.EqualValues(t, 2, n)
		return boom
	})
	require.ErrorIs(t, err, boom)
	require.EqualValues(t, 2, allocateDoc(t, tx, tid, documentnumber.KindQuotation), "number 2 was given back, not skipped")
}

// Allocating outside a transaction would leak a number on any later rollback, so it is refused.
func TestDocumentNumberAllocator_NeedsATransaction(t *testing.T) {
	alloc := adapters.NewDocumentNumberAllocator(sharedPG.Pool(t))
	_, err := alloc.Allocate(t.Context(), tenant.ID(uuid.NewString()), documentnumber.KindSalesOrder)
	require.ErrorIs(t, err, adapters.ErrNoTx)
}

// Concurrent creates of one kind queue on the counter's row lock: every number is distinct and the set
// is exactly 1..N, with no hole under contention.
func TestDocumentNumberAllocator_ConcurrentCreatesAreUniqueAndGapFree(t *testing.T) {
	const racers, perRacer = 8, 5
	tx := pg.NewTransactor(ordersPool(t))
	tid := tenant.ID(uuid.NewString())
	results := make(chan int64, racers*perRacer)
	errs := make(chan error, racers*perRacer)
	var wg sync.WaitGroup
	for range racers {
		wg.Go(func() {
			alloc := adapters.NewDocumentNumberAllocator(sharedPG.Pool(t))
			for range perRacer {
				err := tx.WithinTx(tenantCtx(t, tid), pg.TxScopeTenant, func(ctx context.Context) error {
					n, aerr := alloc.Allocate(ctx, tid, documentnumber.KindSalesOrder)
					results <- n
					return aerr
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
	seen := map[int64]bool{}
	for n := range results {
		require.False(t, seen[n], "duplicate number %d", n)
		seen[n] = true
	}
	require.Len(t, seen, racers*perRacer)
	for n := int64(1); n <= racers*perRacer; n++ {
		require.True(t, seen[n], "number %d is missing: a hole in the sequence", n)
	}
}
