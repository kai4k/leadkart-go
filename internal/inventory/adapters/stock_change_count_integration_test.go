//go:build integration

// SQL-CONTRACT COVERAGE for this file (ADR 0062): stock change requests, stock counts and the drug
// schedule usage count, against real Postgres under RLS.
//
// arch-test:no-timeout-needed — per-test clone database + pgxpool conn
//   timeouts + package-level `task ci:test:int -timeout=15m` bound execution.
//

package adapters_test

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/inventory/adapters"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockchange"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockcount"
)

func newMember() memberid.ID { return memberid.ID(ids.NewV7().String()) }

func TestStockChangeRepository_StoresTheRequestAndDecidesItOnce(t *testing.T) {
	t.Parallel()
	p := repoFixture(t)
	tx := pg.NewTransactor(p)
	repo, reader := adapters.NewStockChangeRepository(p, tx), adapters.NewStockChangeReader(p, tx)
	tid, other := seedTenant(t, p), seedTenant(t, p)
	ctx := tenantCtx(t, tid)
	_, batches := seedProductWithBatches(t, tid, "CHG-1", 0, 90,
		stockSeed{expiry: time.Date(2028, 1, 31, 0, 0, 0, 0, time.UTC), onHand: 10},
		stockSeed{expiry: time.Date(2028, 2, 29, 0, 0, 0, 0, time.UTC)})
	asker := newMember()
	c, err := stockchange.New(stockchange.Snapshot{
		ID: stockchange.ID(ids.NewV7().String()), TenantID: tid, BatchID: batch.ID(batches[0]),
		Type: stockchange.TypeRebatch, TargetBatchID: batch.ID(batches[1]), Quantity: 4, Reason: "wrong box", RequestedBy: asker,
	}, fixedNow)
	require.NoError(t, err)
	require.NoError(t, repo.Add(ctx, c))

	v, err := reader.Get(ctx, tid, c.ID())
	require.NoError(t, err)
	require.Equal(t, string(stockchange.Pending), v.State)
	require.Equal(t, batches[0], v.BatchID)
	require.Equal(t, int64(4), v.Quantity)
	require.Equal(t, "CHG-1-0", v.BatchNumber)
	require.Equal(t, "CHG-1", v.SKU)
	require.NotNil(t, v.ValueAtCostPaise)
	require.Equal(t, int64(200), *v.ValueAtCostPaise)

	// Who sees it: the queue is other members' pending requests, "mine" is the asker's.
	queue, err := reader.Queue(ctx, tid, asker.String(), pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Empty(t, queue, "a member never gets their own request to decide")
	queue, err = reader.Queue(ctx, tid, newMember().String(), pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Len(t, queue, 1)
	mine, err := reader.Mine(ctx, tid, asker.String(), "", pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Len(t, mine, 1)

	// Another company sees and decides nothing.
	_, err = reader.Get(tenantCtx(t, other), other, c.ID())
	require.ErrorIs(t, err, stockchange.ErrNotFound)
	queue, err = reader.Queue(tenantCtx(t, other), other, newMember().String(), pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Empty(t, queue)
	err = repo.UpdateByID(tenantCtx(t, other), other, c.ID(), func(*stockchange.Change) (bool, error) { return true, nil })
	require.ErrorIs(t, err, stockchange.ErrNotFound)

	// Two members deciding at once: the row lock serialises them and one is refused.
	approver := newMember()
	// Each transaction waits a moment for the other to have read the row: without the lock both do.
	var reads atomic.Int32
	both := make(chan struct{})
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Go(func() {
			errs[i] = repo.UpdateByID(ctx, tid, c.ID(), func(c *stockchange.Change) (bool, error) {
				if reads.Add(1) == 2 {
					close(both)
				}
				select {
				case <-both:
				case <-time.After(300 * time.Millisecond):
				}
				return true, c.Reject(approver, "not wrong", fixedNow)
			})
		})
	}
	wg.Wait()
	if errs[0] != nil {
		errs[0], errs[1] = errs[1], errs[0]
	}
	require.NoError(t, errs[0])
	require.ErrorIs(t, errs[1], stockchange.ErrNotPending)

	v, err = reader.Get(ctx, tid, c.ID())
	require.NoError(t, err)
	require.Equal(t, string(stockchange.Rejected), v.State)
	require.Equal(t, approver.String(), v.DecidedBy)
	require.Equal(t, "not wrong", v.DecisionReason)
	queue, err = reader.Queue(ctx, tid, newMember().String(), pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Empty(t, queue)
}

func TestStockCountRepository_OneOpenCountKeepsItsTallies(t *testing.T) {
	t.Parallel()
	p := repoFixture(t)
	tx := pg.NewTransactor(p)
	repo, reader := adapters.NewStockCountRepository(p, tx), adapters.NewStockCountReader(p, tx)
	tid, other := seedTenant(t, p), seedTenant(t, p)
	ctx := tenantCtx(t, tid)
	_, batches := seedProductWithBatches(t, tid, "CNT-1", 0, 90,
		stockSeed{expiry: time.Date(2028, 1, 31, 0, 0, 0, 0, time.UTC), onHand: 10},
		stockSeed{expiry: time.Date(2028, 2, 29, 0, 0, 0, 0, time.UTC)})

	stocked, err := repo.StockedBatchIDs(ctx, tid, 10)
	require.NoError(t, err)
	require.Equal(t, []batch.ID{batch.ID(batches[0])}, stocked, "an empty batch is not counted")

	starter := newMember()
	newCount := func() *stockcount.Count {
		c, cerr := stockcount.New(stockcount.ID(ids.NewV7().String()), tid, starter, stocked, fixedNow)
		require.NoError(t, cerr)
		return c
	}
	c := newCount()
	require.NoError(t, repo.Add(ctx, c))
	require.ErrorIs(t, repo.Add(ctx, newCount()), stockcount.ErrInProgress)

	require.NoError(t, repo.UpdateByID(ctx, tid, c.ID(), func(c *stockcount.Count) (bool, error) {
		if err := c.Record(starter, stocked[0], 10, 12); err != nil {
			return false, err
		}
		return true, c.Submit(starter, fixedNow)
	}))
	v, err := reader.Get(ctx, tid, c.ID())
	require.NoError(t, err)
	require.Equal(t, string(stockcount.Submitted), v.State)
	require.Equal(t, starter.String(), v.SubmittedBy)
	require.Equal(t, [3]int64{1, 1, 1}, [3]int64{v.LineCount, v.CountedCount, v.DifferenceCount})
	require.Len(t, v.Lines, 1)
	require.Equal(t, int64(10), *v.Lines[0].SystemQty)
	require.Equal(t, int64(12), *v.Lines[0].Counted)
	require.Equal(t, "CNT-1-0", v.Lines[0].BatchNumber)

	// The stored tallies are what the next change reads.
	approver := newMember()
	require.NoError(t, repo.UpdateByID(ctx, tid, c.ID(), func(c *stockcount.Count) (bool, error) {
		return true, c.Post(approver, fixedNow)
	}))
	posted, err := reader.List(ctx, tid, stockcount.Posted, pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Len(t, posted, 1)
	require.Equal(t, approver.String(), posted[0].PostedBy)
	open, err := reader.List(ctx, tid, stockcount.Submitted, pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Empty(t, open)
	require.NoError(t, repo.Add(ctx, newCount()), "a posted count no longer blocks the next one")

	octx := tenantCtx(t, other)
	_, err = reader.Get(octx, other, c.ID())
	require.ErrorIs(t, err, stockcount.ErrNotFound)
	list, err := reader.List(octx, other, "", pagination.Cursor{}, 10)
	require.NoError(t, err)
	require.Empty(t, list)
	err = repo.UpdateByID(octx, other, c.ID(), func(*stockcount.Count) (bool, error) { return true, nil })
	require.ErrorIs(t, err, stockcount.ErrNotFound)
}

func TestScheduleUsageReader_CountsOnlyOwnProductsThatCarryAClass(t *testing.T) {
	t.Parallel()
	p := repoFixture(t)
	tx := pg.NewTransactor(p)
	reader := adapters.NewScheduleUsageReader(p, tx)
	tid, other := seedTenant(t, p), seedTenant(t, p)
	ctx := tenantCtx(t, tid)
	pid, _ := seedProductWithBatches(t, tid, "SCH-1", 0, 90)
	seedProductWithBatches(t, tid, "SCH-2", 0, 90)

	n, err := reader.CountWithAnyClass(ctx, tid)
	require.NoError(t, err)
	require.Zero(t, n)

	class := ids.NewV7().String()
	require.NoError(t, adapters.NewProductRepository(p, tx).UpdateByID(ctx, tid, pid, func(prod *product.Product) (bool, error) {
		return true, prod.Update(newMember(), product.UpdateSpec{DrugScheduleClassID: &class}, fixedNow)
	}))

	n, err = reader.CountWithAnyClass(ctx, tid)
	require.NoError(t, err)
	require.Equal(t, int64(1), n)
	n, err = reader.CountWithAnyClass(tenantCtx(t, other), other)
	require.NoError(t, err)
	require.Zero(t, n)
}
