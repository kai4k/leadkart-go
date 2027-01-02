//go:build integration

// arch-test:no-timeout-needed — per-test clone database; statements run on t.Context().

package adapters_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/inventory/adapters"
	"github.com/leadkart/leadkart-go/internal/inventory/app/policytest"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
)

var (
	newestMovement = listquery.Sort{Key: "occurred", Dir: listquery.Desc}
	oldestMovement = listquery.Sort{Key: "occurred", Dir: listquery.Asc}
)

// moved records one movement of the batch at the given time.
func (r *stockRig) moved(t *testing.T, b *batch.Batch, typ batch.MovementType, at time.Time) string {
	t.Helper()
	qty := int64(1)
	if typ == batch.MovementOutbound || typ == batch.MovementWriteOff {
		qty = -1
	}
	m, err := stockmovement.New(stockmovement.ID(ids.NewV7().String()), stockmovement.Spec{
		BatchID: b.ID(), ProductID: b.ProductID(), TenantID: r.tid, Type: typ, Quantity: qty,
		QuantityOnHandAfter: 5, Reason: "test", ActorMembershipID: r.actor,
	}, at)
	require.NoError(t, err)
	pool := repoFixture(t)
	require.NoError(t, adapters.NewStockMovementRepository(pool, pg.NewTransactor(pool)).Add(r.ctx, m))
	return m.ID().String()
}

// readMovements walks every page of the register and answers the movements' ids in the order read.
func readMovements(t *testing.T, rig *stockRig, q query.ListMovementRegisterQuery) []string {
	t.Helper()
	pool := repoFixture(t)
	handler := query.NewListMovementRegisterHandler(adapters.NewMovementRegisterReader(pool, pg.NewTransactor(pool)), adapters.NewStockMovementRepository(pool, pg.NewTransactor(pool)), policytest.Default())
	q.TenantID = rig.tid
	got := []string{}
	for pages := 0; ; pages++ {
		require.Less(t, pages, 50, "the walk does not end")
		page, err := handler.Handle(rig.ctx, q)
		require.NoError(t, err)
		for _, v := range page.Items {
			require.NotEmpty(t, v.ProductName)
			require.NotEmpty(t, v.BatchNumber)
			got = append(got, v.ID)
		}
		if !page.HasMore {
			return got
		}
		q.Cursor, err = pagination.DecodeFor(page.NextCursor, pagination.BindTenant(pagination.ListInventoryMovements, rig.tid.String()),
			q.Sort.String(), pagination.ValueTime)
		require.NoError(t, err)
	}
}

func TestMovementRegister_FiltersSortsAndPages(t *testing.T) {
	t.Parallel()
	rig := newStockRig(t)
	one := rig.product(t, product.Spec{DosageForm: "Tablet"})
	two := rig.product(t, product.Spec{DosageForm: "Tablet"})
	a := rig.importedBatch(t, one, batch.ImportSpec{}, 0)
	b := rig.importedBatch(t, two, batch.ImportSpec{}, 0)
	day := func(d, h int) time.Time { return time.Date(2026, 3, d, h, 0, 0, 0, time.UTC) }
	m1 := rig.moved(t, a, batch.MovementInbound, day(1, 6))
	m2 := rig.moved(t, b, batch.MovementInbound, day(2, 6))
	m3 := rig.moved(t, a, batch.MovementOutbound, day(3, 6))
	m4 := rig.moved(t, b, batch.MovementWriteOff, day(3, 6)) // ties with m3: the later id is newer
	m5 := rig.moved(t, a, batch.MovementInbound, day(4, 20)) // 5 March in India

	march3, march4, march5 := day(3, 0), day(4, 0), day(5, 0)
	inbound := []batch.MovementType{batch.MovementInbound}
	for name, tc := range map[string]struct {
		q    query.ListMovementRegisterQuery
		want []string
	}{
		"newest first":                {query.ListMovementRegisterQuery{Sort: newestMovement}, []string{m5, m4, m3, m2, m1}},
		"oldest first":                {query.ListMovementRegisterQuery{Sort: oldestMovement}, []string{m1, m2, m3, m4, m5}},
		"one type":                    {query.ListMovementRegisterQuery{Sort: newestMovement, Types: inbound}, []string{m5, m2, m1}},
		"one type, oldest":            {query.ListMovementRegisterQuery{Sort: oldestMovement, Types: inbound}, []string{m1, m2, m5}},
		"two types":                   {query.ListMovementRegisterQuery{Sort: newestMovement, Types: []batch.MovementType{batch.MovementOutbound, batch.MovementWriteOff}}, []string{m4, m3}},
		"one medicine":                {query.ListMovementRegisterQuery{Sort: newestMovement, ProductID: one.String()}, []string{m5, m3, m1}},
		"one medicine and type":       {query.ListMovementRegisterQuery{Sort: oldestMovement, ProductID: one.String(), Types: inbound}, []string{m1, m5}},
		"one batch":                   {query.ListMovementRegisterQuery{Sort: newestMovement, BatchID: b.ID().String()}, []string{m4, m2}},
		"a batch of another medicine": {query.ListMovementRegisterQuery{Sort: oldestMovement, BatchID: b.ID().String(), ProductID: one.String()}, []string{}},
		"a range of days":             {query.ListMovementRegisterQuery{Sort: newestMovement, From: &march3, To: &march4}, []string{m4, m3}},
		"a day in India":              {query.ListMovementRegisterQuery{Sort: newestMovement, From: &march5, To: &march5}, []string{m5}},
	} {
		for _, size := range []int{1, 2, 20} {
			q := tc.q
			q.PageSize = size
			require.Equal(t, tc.want, readMovements(t, rig, q), "%s, page size %d", name, size)
		}
	}

	other := newStockRig(t)
	require.Empty(t, readMovements(t, other, query.ListMovementRegisterQuery{Sort: newestMovement, BatchID: a.ID().String()}), "another company's batch")
}
