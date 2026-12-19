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
