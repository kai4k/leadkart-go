//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; a handful of short tenant-scoped reads over a few seeded rows.
// arch-test:parallel-safe — a fresh tenant id, RLS isolation.
// arch-test:raw-sql-justified — every seeded product carries the same name; the owner renames them so the name order is visible.

package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/lifecycle"
	"github.com/leadkart/leadkart-go/internal/common/listquery"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/inventory/adapters"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

// Each name and stock order answers the filtered medicines once, in order, whatever the page size: the nearest
// expiry order crosses from the dated medicines to those without one.
func TestListProductsSorted_OrderAndPagesAgree(t *testing.T) {
	t.Parallel()
	rig := newStockRig(t)
	pool := repoFixture(t)
	reader := adapters.NewProductReader(pool, pg.NewTransactor(pool))
	w := windowAt(fixedNow, 1)

	a := rig.product(t, product.Spec{DosageForm: "Tablet"})
	rig.batch(t, a, monthEnd(2027, time.June), 20, 0, 0)
	b := rig.product(t, product.Spec{DosageForm: "Syrup"})
	rig.batch(t, b, monthEnd(2028, time.January), 5, 0, 0)
	c := rig.product(t, product.Spec{DosageForm: "Capsule"})
	d := rig.product(t, product.Spec{DosageForm: "Tablet"})
	rig.batch(t, d, monthEnd(2027, time.February), 50, 0, 0)
	e := rig.product(t, product.Spec{DosageForm: "Tablet"})
	rig.recompute(t, a, b, c, d, e)

	ctx := t.Context()
	owner, err := pgx.Connect(ctx, sharedPG.OwnerDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = owner.Close(context.WithoutCancel(ctx)) })
	for id, name := range map[product.ID]string{a: "delta", b: "Alpha", c: "charlie", d: "bravo", e: "Echo"} {
		_, err = owner.Exec(ctx, `UPDATE inventory.products SET name = $2 WHERE id = $1`, id.String(), name)
		require.NoError(t, err)
	}

	// walk reads the whole list a page of size at a time, the way the handler does.
	walk := func(sort listquery.Sort, f query.ProductListFilter, size int) []string {
		t.Helper()
		out := []string{}
		cursor := pagination.Cursor{}
		for range 10 {
			scan, lerr := reader.ListProductsSorted(rig.ctx, rig.tid, f, w, sort, cursor, size+1)
			require.NoError(t, lerr)
			rows := scan.Rows[:min(size, len(scan.Rows))]
			for _, r := range rows {
				out = append(out, r.View.ID)
			}
			if len(scan.Rows) <= size {
				require.Nil(t, scan.Resume)
				return out
			}
			cursor = rows[len(rows)-1].Key.Cursor(sort)
		}
		t.Fatal("the list did not end")
		return nil
	}
	as, bs, cs, ds, es := a.String(), b.String(), c.String(), d.String(), e.String()
	asc := func(key string) listquery.Sort { return listquery.Sort{Key: key, Dir: listquery.Asc} }
	desc := func(key string) listquery.Sort { return listquery.Sort{Key: key, Dir: listquery.Desc} }

	tablets := query.ProductListFilter{DosageForms: []string{"tablet"}}
	for _, tc := range []struct {
		sort             listquery.Sort
		all, onlyTablets []string
	}{
		{asc("name"), []string{bs, ds, cs, as, es}, []string{ds, as, es}},
		{desc("on_hand"), []string{ds, as, bs, es, cs}, []string{ds, as, es}},
		{asc("on_hand"), []string{cs, es, bs, as, ds}, []string{es, as, ds}},
		{desc("stock_value"), []string{ds, as, bs, es, cs}, []string{ds, as, es}},
		{asc("nearest_expiry"), []string{ds, as, bs, cs, es}, []string{ds, as, es}},
	} {
		for _, size := range []int{1, 2, 3, 50} {
			if diff := cmp.Diff(tc.all, walk(tc.sort, query.ProductListFilter{}, size)); diff != "" {
				t.Errorf("%s, pages of %d (-want +got):\n%s", tc.sort, size, diff)
			}
			if diff := cmp.Diff(tc.onlyTablets, walk(tc.sort, tablets, size)); diff != "" {
				t.Errorf("%s, tablets, pages of %d (-want +got):\n%s", tc.sort, size, diff)
			}
		}
		require.Equal(t, []string{}, walk(tc.sort, query.ProductListFilter{Status: lifecycle.FilterInactive}, 2), "%s: none inactive", tc.sort)
		require.ElementsMatch(t, []string{cs, es}, walk(tc.sort, query.ProductListFilter{OutOfStock: true}, 1), "%s: out of stock", tc.sort)
	}
}

// A medicine is in every stock order from the moment it is stored, whichever way it was stored: its facts row is
// written with it, not by a later event.
func TestListProductsSorted_ANewMedicineIsInEveryOrder(t *testing.T) {
	t.Parallel()
	rig := newStockRig(t)
	pool := repoFixture(t)
	reader := adapters.NewProductReader(pool, pg.NewTransactor(pool))

	single := rig.product(t, product.Spec{DosageForm: "Tablet"})
	imported := rig.importedProduct(t, product.ImportSpec{Active: true})
	require.NoError(t, rig.products.AddMany(rig.ctx, rig.tid, []*product.Product{imported}))

	for _, sort := range []listquery.Sort{
		{Key: "on_hand", Dir: listquery.Asc}, {Key: "on_hand", Dir: listquery.Desc},
		{Key: "stock_value", Dir: listquery.Desc}, {Key: "nearest_expiry", Dir: listquery.Asc},
	} {
		scan, lerr := reader.ListProductsSorted(rig.ctx, rig.tid, query.ProductListFilter{}, windowAt(fixedNow, 1), sort, pagination.Cursor{}, 10)
		require.NoError(t, lerr)
		got := []string{}
		for _, r := range scan.Rows {
			got = append(got, r.View.ID)
		}
		require.ElementsMatch(t, []string{single.String(), imported.ID().String()}, got, "%s", sort)
	}
}

// byNearestExpiry reads the nearest expiry order a page of size at a time, the way the handler does, as "id expiry
// shown" lines ("-" for a medicine with no expiry ahead), on the business day 2026-05-24.
func byNearestExpiry(t *testing.T, rig *stockRig, f query.ProductListFilter, size int) []string {
	t.Helper()
	pool := repoFixture(t)
	reader := adapters.NewProductReader(pool, pg.NewTransactor(pool))
	sort := listquery.Sort{Key: "nearest_expiry", Dir: listquery.Asc}
	got, cursor := []string{}, pagination.Cursor{}
	for range 10 {
		scan, err := reader.ListProductsSorted(rig.ctx, rig.tid, f, windowAt(fixedNow, 1), sort, cursor, size+1)
		require.NoError(t, err)
		rows := scan.Rows[:min(size, len(scan.Rows))]
		for _, r := range rows {
			shown := "-"
			if r.View.EarliestExpiry != nil {
				shown = r.View.EarliestExpiry.Format(time.DateOnly)
			}
			got = append(got, r.View.ID+" "+shown)
		}
		if len(scan.Rows) <= size {
			require.Nil(t, scan.Resume)
			return got
		}
		cursor = rows[len(rows)-1].Key.Cursor(sort)
	}
	t.Fatal("the list did not end")
	return nil
}

// The nearest expiry order is by the expiry the row shows: the soonest SELLABLE batch with stock (in date, with an
// MRP and a batch number). An expired or unpriced batch neither places a medicine nor hides its later stock.
func TestListProductsSorted_NearestExpiryIsTheExpiryShown(t *testing.T) {
	t.Parallel()
	rig := newStockRig(t)

	lapsedThenLate := rig.product(t, product.Spec{DosageForm: "Tablet"})
	rig.batch(t, lapsedThenLate, monthEnd(2026, time.January), 4, 0, 0)
	rig.batch(t, lapsedThenLate, monthEnd(2028, time.March), 4, 0, 0)
	soon := rig.product(t, product.Spec{DosageForm: "Tablet"})
	rig.batch(t, soon, monthEnd(2027, time.January), 4, 0, 0)
	rig.batch(t, soon, monthEnd(2027, time.September), 4, 0, 0)
	unpricedThenMid := rig.product(t, product.Spec{DosageForm: "Tablet"})
	rig.importedBatch(t, unpricedThenMid, batch.ImportSpec{ExpiryDate: monthEnd(2026, time.August)}, 4)
	rig.batch(t, unpricedThenMid, monthEnd(2027, time.June), 4, 0, 0)
	allLapsed := rig.product(t, product.Spec{DosageForm: "Tablet"})
	rig.batch(t, allLapsed, monthEnd(2025, time.December), 4, 0, 0)
	rig.recompute(t, lapsedThenLate, soon, unpricedThenMid, allLapsed)

	want := []string{
		soon.String() + " 2027-01-31", unpricedThenMid.String() + " 2027-06-30",
		lapsedThenLate.String() + " 2028-03-31", allLapsed.String() + " -",
	}
	for _, size := range []int{1, 2, 50} {
		if diff := cmp.Diff(want, byNearestExpiry(t, rig, query.ProductListFilter{}, size)); diff != "" {
			t.Errorf("pages of %d (-want +got):\n%s", size, diff)
		}
	}
}

// Each medicine is in the order once: medicines sharing an expiry keep their places across a page boundary, two
// batches of one medicine on one expiry count once, and a batch with nothing to sell does not place its medicine.
func TestListProductsSorted_NearestExpiryTiesAndUnsellableEarlierBatches(t *testing.T) {
	t.Parallel()
	rig := newStockRig(t)

	first := rig.product(t, product.Spec{DosageForm: "Tablet"})
	rig.batch(t, first, monthEnd(2027, time.January), 4, 0, 0)
	rig.batch(t, first, monthEnd(2027, time.January), 4, 0, 0)
	second := rig.product(t, product.Spec{DosageForm: "Tablet"})
	rig.batch(t, second, monthEnd(2027, time.January), 4, 0, 0)
	heldFirst := rig.product(t, product.Spec{DosageForm: "Tablet"})
	rig.batch(t, heldFirst, monthEnd(2026, time.September), 4, 0, 4)
	rig.batch(t, heldFirst, monthEnd(2027, time.March), 4, 0, 0)
	emptyFirst := rig.product(t, product.Spec{DosageForm: "Tablet"})
	rig.batch(t, emptyFirst, monthEnd(2026, time.October), 0, 0, 0)
	rig.batch(t, emptyFirst, monthEnd(2027, time.April), 4, 0, 0)
	rig.recompute(t, first, second, heldFirst, emptyFirst)

	want := []string{
		first.String() + " 2027-01-31", second.String() + " 2027-01-31",
		heldFirst.String() + " 2027-03-31", emptyFirst.String() + " 2027-04-30",
	}
	for _, size := range []int{1, 2, 50} {
		if diff := cmp.Diff(want, byNearestExpiry(t, rig, query.ProductListFilter{}, size)); diff != "" {
			t.Errorf("pages of %d (-want +got):\n%s", size, diff)
		}
	}
}

// Under the expiring filter the order ends at the window: later stock and medicines with nothing to sell are out.
func TestListProductsSorted_NearestExpiryUnderTheExpiringFilter(t *testing.T) {
	t.Parallel()
	rig := newStockRig(t)

	soon := rig.product(t, product.Spec{DosageForm: "Tablet"})
	rig.batch(t, soon, monthEnd(2027, time.January), 4, 0, 0)
	sooner := rig.product(t, product.Spec{DosageForm: "Tablet"})
	rig.batch(t, sooner, monthEnd(2026, time.September), 4, 0, 0)
	rig.batch(t, sooner, monthEnd(2028, time.March), 4, 0, 0)
	late := rig.product(t, product.Spec{DosageForm: "Tablet"})
	rig.batch(t, late, monthEnd(2028, time.March), 4, 0, 0)
	bare := rig.product(t, product.Spec{DosageForm: "Tablet"})
	rig.recompute(t, soon, sooner, late, bare)

	within := query.ProductListFilter{ExpiringWithinDays: new(365)}
	want := []string{sooner.String() + " 2026-09-30", soon.String() + " 2027-01-31"}
	for _, size := range []int{1, 2, 50} {
		if diff := cmp.Diff(want, byNearestExpiry(t, rig, within, size)); diff != "" {
			t.Errorf("pages of %d (-want +got):\n%s", size, diff)
		}
	}
}
