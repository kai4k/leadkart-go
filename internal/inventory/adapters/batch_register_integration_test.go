//go:build integration

// arch-test:no-timeout-needed — per-test clone database; statements run on t.Context().

package adapters_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/inventory/adapters"
	"github.com/leadkart/leadkart-go/internal/inventory/app/policytest"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

var (
	byExpiry   = listquery.Sort{Key: "expiry", Dir: listquery.Asc}
	byQuantity = listquery.Sort{Key: "quantity", Dir: listquery.Desc}
	byReceived = listquery.Sort{Key: "received", Dir: listquery.Desc}
)

var registerKinds = map[string]pagination.ValueKind{"expiry": pagination.ValueTime.Nullable(), "quantity": pagination.ValueNum, "received": pagination.ValueTime}

// readRegister walks every page of the register and answers the batches' ids in the order read.
func readRegister(t *testing.T, rig *stockRig, q query.ListBatchRegisterQuery) []string {
	t.Helper()
	pool := repoFixture(t)
	handler := query.NewListBatchRegisterHandler(adapters.NewBatchRegisterReader(pool, pg.NewTransactor(pool)), policytest.Default(),
		func() time.Time { return fixedNow })
	q.TenantID = rig.tid
	got := []string{}
	for pages := 0; ; pages++ {
		require.Less(t, pages, 50, "the walk does not end")
		page, err := handler.Handle(rig.ctx, q)
		require.NoError(t, err)
		for _, v := range page.Items {
			require.NotEmpty(t, v.ProductName)
			got = append(got, v.ID)
		}
		if !page.HasMore {
			return got
		}
		q.Cursor, err = pagination.DecodeFor(page.NextCursor, pagination.BindTenant(pagination.ListInventoryBatches, rig.tid.String()),
			q.Sort.String(), registerKinds[q.Sort.Key])
		require.NoError(t, err)
	}
}

func batchIDs(bs ...*batch.Batch) []string {
	ids := []string{}
	for _, b := range bs {
		ids = append(ids, b.ID().String())
	}
	return ids
}

func TestBatchRegister_FiltersAndSorts(t *testing.T) {
	t.Parallel()
	rig := newStockRig(t)
	one := rig.product(t, product.Spec{DosageForm: "Tablet"})
	two := rig.product(t, product.Spec{DosageForm: "Tablet"})
	gone := rig.importedBatch(t, one, batch.ImportSpec{ExpiryDate: monthEnd(2026, time.January), ManufacturerName: "Acme Labs"}, 0) // printed expiry passed: takes no stock
	soon := rig.importedBatch(t, one, batch.ImportSpec{ExpiryDate: monthEnd(2026, time.December), ManufacturerName: " acme labs ", MRPPaise: new(int64(1000))}, 10)
	empty := rig.importedBatch(t, two, batch.ImportSpec{ExpiryDate: monthEnd(2028, time.June), ManufacturerName: "Beta", MRPPaise: new(int64(1000))}, 0)
	undated := rig.importedBatch(t, two, batch.ImportSpec{}, 7)

	for name, tc := range map[string]struct {
		q    query.ListBatchRegisterQuery
		want []string
	}{
		"expiry, undated last": {query.ListBatchRegisterQuery{Sort: byExpiry}, batchIDs(gone, soon, empty, undated)},
		"quantity":             {query.ListBatchRegisterQuery{Sort: byQuantity}, batchIDs(soon, undated, empty, gone)},
		"received":             {query.ListBatchRegisterQuery{Sort: byReceived}, batchIDs(undated, empty, soon, gone)},
		"one product":          {query.ListBatchRegisterQuery{Sort: byExpiry, ProductID: two.String()}, batchIDs(empty, undated)},
		"sellable":             {query.ListBatchRegisterQuery{Sort: byExpiry, Status: query.RegisterStatusSellable}, batchIDs(soon, empty)},
		"expired":              {query.ListBatchRegisterQuery{Sort: byExpiry, Status: query.RegisterStatusExpired}, batchIDs(gone)},
		"in stock":             {query.ListBatchRegisterQuery{Sort: byExpiry, HasStock: true}, batchIDs(soon, undated)},
		"maker, any case":      {query.ListBatchRegisterQuery{Sort: byExpiry, Maker: "acme labs"}, batchIDs(gone, soon)},
		"number prefix":        {query.ListBatchRegisterQuery{Sort: byExpiry, NumberPrefix: strings.ToLower(soon.BatchNumber())}, batchIDs(soon)},
		"expiring within":      {query.ListBatchRegisterQuery{Sort: byExpiry, ExpiringWithinDays: new(365)}, batchIDs(gone, soon)},
		"expiry range":         {query.ListBatchRegisterQuery{Sort: byQuantity, ExpiryFrom: new(monthEnd(2026, time.June)), ExpiryTo: new(monthEnd(2028, time.June))}, batchIDs(soon, empty)},
	} {
		t.Run(name, func(t *testing.T) { // arch-test:serial — shares one seeded company
			require.Equal(t, tc.want, readRegister(t, rig, tc.q))
		})
	}
}

func TestBatchRegister_PagesAcrossUndatedBatches(t *testing.T) {
	t.Parallel()
	rig := newStockRig(t)
	one := rig.product(t, product.Spec{DosageForm: "Tablet"})
	june := batch.ImportSpec{ExpiryDate: monthEnd(2027, time.June)}
	a := rig.importedBatch(t, one, june, 1)
	undatedA := rig.importedBatch(t, one, batch.ImportSpec{}, 1)
	b := rig.importedBatch(t, one, june, 2)
	c := rig.importedBatch(t, one, batch.ImportSpec{ExpiryDate: monthEnd(2027, time.January)}, 2)
	undatedB := rig.importedBatch(t, one, batch.ImportSpec{}, 2)

	for _, tc := range []struct {
		sort listquery.Sort
		want []string
	}{
		{byExpiry, batchIDs(c, a, b, undatedA, undatedB)},
		{byQuantity, batchIDs(undatedB, c, b, undatedA, a)},
		{byReceived, batchIDs(undatedB, c, b, undatedA, a)},
	} {
		for size := 1; size <= len(tc.want)+1; size++ { // size 3 ends exactly at the region boundary
			require.Equal(t, tc.want, readRegister(t, rig, query.ListBatchRegisterQuery{Sort: tc.sort, PageSize: size}),
				"%s, page size %d", tc.sort, size)
		}
	}
	require.True(t, slices.IsSorted(batchIDs(a, undatedA, b)), "the ties above read ids as minted in order")
}

func TestBatchRegister_ABatchWithoutAnMRPIsNotSellable(t *testing.T) {
	t.Parallel()
	rig := newStockRig(t)
	one := rig.product(t, product.Spec{DosageForm: "Tablet"})
	december := monthEnd(2026, time.December)
	priced := rig.importedBatch(t, one, batch.ImportSpec{ExpiryDate: december, MRPPaise: new(int64(1000))}, 5)
	rig.importedBatch(t, one, batch.ImportSpec{ExpiryDate: december}, 5)

	for _, sort := range []listquery.Sort{byExpiry, byQuantity, byReceived} {
		require.Equal(t, batchIDs(priced), readRegister(t, rig, query.ListBatchRegisterQuery{Sort: sort, Status: query.RegisterStatusSellable}), "%s", sort)
	}
}
