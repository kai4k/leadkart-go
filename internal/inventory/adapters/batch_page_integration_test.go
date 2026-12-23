//go:build integration

// arch-test:no-timeout-needed — per-test clone database; each case is a handful of short
// tenant-scoped statements on a fresh tenant.

package adapters_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

// A product's batch page is ordered expiry_date DESC NULLS FIRST, id DESC and is one statement merging two walks (the
// batches without an expiry, then the dated ones). Paged at every size, across the boundary between the
// regions and over two batches that share an expiry, it returns every batch exactly once, in order; the
// sellable bound drops the expired dated batches and never a batch without an expiry.
//
// SQL-contract: ListBatchesByProductPage (both walks and their merge), and the cursor of a batch without
// an expiry (no date).
func TestBatchRepository_ListByProductPage_PagesAcrossTheNoExpiryRegion(t *testing.T) {
	t.Parallel()
	rig := newStockRig(t)
	pid := rig.product(t, product.Spec{DosageForm: "Tablet"})
	var none, dated []*batch.Batch
	for i := range 3 {
		none = append(none, rig.numberlessBatch(t, pid, fmt.Sprintf("page|%d", i), batch.ImportSpec{}, 0))
	}
	for _, m := range []time.Month{time.January, time.February, time.March, time.March, time.April} {
		spec := fullBatchSpec()
		spec.ExpiryDate = monthEnd(2028, m)
		dated = append(dated, rig.importedBatch(t, pid, spec, 0))
	}
	// the order: no expiry (id desc), then expiry desc, id desc
	order := func(bs []*batch.Batch, keep func(*batch.Batch) bool) []string {
		var kept []*batch.Batch
		for _, b := range bs {
			if keep(b) {
				kept = append(kept, b)
			}
		}
		slices.SortFunc(kept, func(a, b *batch.Batch) int {
			if c := b.ExpiryDate().Compare(a.ExpiryDate()); c != 0 {
				return c
			}
			return strings.Compare(b.ID().String(), a.ID().String())
		})
		ids := make([]string, 0, len(kept))
		for _, b := range kept {
			ids = append(ids, b.ID().String())
		}
		return ids
	}
	all := func(*batch.Batch) bool { return true }
	sellable := func(b *batch.Batch) bool {
		return !b.HasExpiry() || !b.ExpiryDate().Before(monthEnd(2028, time.February))
	}
	for name, tc := range map[string]struct {
		filter batch.ListFilter
		keep   func(*batch.Batch) bool
	}{
		"expired included": {batch.ListFilter{IncludeExpired: true, MinSellable: monthEnd(2028, time.February)}, all},
		"sellable only":    {batch.ListFilter{MinSellable: monthEnd(2028, time.February)}, sellable},
	} {
		want := append(order(none, tc.keep), order(dated, tc.keep)...)
		for size := 1; size <= len(want)+1; size++ { // sizes 3 and 4 end exactly at the region boundary
			var got []string
			var cursor pagination.Cursor
			for pages := 0; ; pages++ {
				require.Less(t, pages, len(want)+2, "%s, page size %d: the walk does not end", name, size)
				page, err := rig.batches.ListByProductPage(rig.ctx, rig.tid, pid, tc.filter, cursor, size)
				require.NoError(t, err)
				for _, b := range page.Items {
					got = append(got, b.ID().String())
				}
				if !page.HasMore {
					break
				}
				var derr error
				cursor, derr = pagination.Decode(page.NextCursor, pagination.BindTenant(pagination.ListInventoryProductBatches, rig.tid))
				require.NoError(t, derr)
			}
			require.Equal(t, want, got, "%s, page size %d", name, size)
		}
	}
}
