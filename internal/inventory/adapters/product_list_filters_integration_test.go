//go:build integration

// arch-test:no-timeout-needed — shared pgtest container; a handful of short tenant-scoped reads over a few seeded rows.
// arch-test:parallel-safe — a fresh tenant id, RLS isolation.

package adapters_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/inventory/adapters"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

// Each filter of the medicines list answers exactly its rows; filters combine with AND, the values of one with OR.
func TestListProducts_FiltersReturnExactlyTheirRows(t *testing.T) {
	t.Parallel()
	rig := newStockRig(t)
	pool := repoFixture(t)
	reader := adapters.NewProductReader(pool, pg.NewTransactor(pool))
	w := windowAt(fixedNow, 1)
	scheduleH, scheduleX, gst5 := uuid.NewString(), uuid.NewString(), uuid.NewString()

	a := rig.product(t, product.Spec{DosageForm: "Tablet", Manufacturer: "Acme", ProductCategory: "Cardiac", DrugScheduleClassID: scheduleH, GSTRateID: gst5})
	rig.batch(t, a, monthEnd(2027, time.June), 20, 0, 0)
	b := rig.product(t, product.Spec{DosageForm: "Syrup", Manufacturer: "Zed, Pharma", DrugScheduleClassID: scheduleX})
	rig.batch(t, b, monthEnd(2026, time.May), 5, 0, 0) // past the cut-off: nothing to sell
	c := rig.product(t, product.Spec{DosageForm: "Capsule"})

	// own_brand is set through the update path, the eight-digit HSN through the correction path the app uses.
	own := true
	require.NoError(t, rig.products.UpdateByID(rig.ctx, rig.tid, c, func(p *product.Product) (bool, error) {
		return true, p.Update(rig.actor, product.UpdateSpec{OwnBrand: &own}, fixedNow)
	}))
	hsn := "30049099"
	require.NoError(t, rig.products.UpdateByID(rig.ctx, rig.tid, b, func(p *product.Product) (bool, error) {
		return true, p.Correct(rig.actor, product.Correction{HSNCode: &hsn}, "the seeded code is a four-digit heading", fixedNow)
	}))

	list := func(f query.ProductListFilter) []string {
		t.Helper()
		views, lerr := reader.ListProducts(rig.ctx, rig.tid, f, w, pagination.Cursor{}, 50)
		require.NoError(t, lerr)
		return viewIDs(views)
	}
	as, bs, cs := a.String(), b.String(), c.String()

	require.Equal(t, []string{cs, bs, as}, list(query.ProductListFilter{}), "no filter")
	require.Equal(t, []string{as}, list(query.ProductListFilter{Categories: []string{"cardiac"}}))
	require.Equal(t, []string{cs, as}, list(query.ProductListFilter{DosageForms: []string{"tablet", "capsule"}}))
	require.Equal(t, []string{bs}, list(query.ProductListFilter{Manufacturers: []string{"zed, pharma"}}))
	require.Equal(t, []string{bs, as}, list(query.ProductListFilter{ScheduleClassIDs: []string{scheduleH, scheduleX}}))
	require.Equal(t, []string{as}, list(query.ProductListFilter{GSTRateIDs: []string{gst5}}))
	require.Equal(t, []string{bs}, list(query.ProductListFilter{HSNPrefix: "300490"}))
	require.Equal(t, []string{cs, bs, as}, list(query.ProductListFilter{HSNPrefix: "3004"}))
	require.Equal(t, []string{cs, bs}, list(query.ProductListFilter{OutOfStock: true}), "no sellable unit, whatever is on the shelf")
	require.Equal(t, []string{cs}, list(query.ProductListFilter{OwnBrand: true}))
	require.Empty(t, list(query.ProductListFilter{OwnBrand: true, DosageForms: []string{"tablet"}}))
}
