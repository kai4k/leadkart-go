//go:build integration

// arch-test:no-timeout-needed — per-test clone database; each case is a handful of short
// tenant-scoped statements on a fresh tenant.

package adapters_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/adapters"
	"github.com/leadkart/leadkart-go/internal/inventory/app/query"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
)

// requireSchedule makes the company require a drug schedule on every product (Inventory's replica of
// its commerce policy), so a missing schedule is a gap.
func (r *stockRig) requireSchedule(t *testing.T) {
	t.Helper()
	pool := repoFixture(t)
	p := commercepolicy.Default()
	p.DrugSchedule.Mode = commercepolicy.DrugScheduleRequired
	ok, err := adapters.NewPolicyReplicaRepository(pool, pg.NewTransactor(pool)).
		StoreIfNewer(r.ctx, r.tid, commercepolicy.Versioned{Version: 1, Policy: p})
	require.NoError(t, err)
	require.True(t, ok)
}

// fullProductSpec is an imported product with every catalogue field.
func fullProductSpec() product.ImportSpec {
	return product.ImportSpec{
		DosageForm: "Tablet", PackSize: "10 x 10", HSNCode: "3004", GSTRateID: uuid.NewString(), GSTRateBps: 1800,
		DrugScheduleClassID: uuid.NewString(), Active: true,
	}
}

// fullBatchSpec is an imported batch with every printed field.
func fullBatchSpec() batch.ImportSpec {
	mrp, cost := int64(25000), int64(18000)
	return batch.ImportSpec{
		ExpiryDate: monthEnd(2028, time.March), ManufacturerName: "Acme", ManufacturingLicenceNumber: "ML-1",
		MRPPaise: &mrp, PurchasePricePaise: &cost,
	}
}

// countsByKind is the counter's answer keyed for asserting: the totals per kind, and per kind each
// field some record misses.
func countsByKind(t *testing.T, c *adapters.CompletenessCounts, tid tenancy.ID) (map[completeness.Kind]completeness.Total, map[completeness.Kind]map[string]int64) {
	t.Helper()
	totals, counts, err := c.Counts(t.Context(), tid)
	require.NoError(t, err)
	byKind := map[completeness.Kind]completeness.Total{}
	for _, tot := range totals {
		byKind[tot.Kind] = tot
	}
	missing := map[completeness.Kind]map[string]int64{}
	for _, cnt := range counts {
		if cnt.Records > 0 {
			if missing[cnt.Kind] == nil {
				missing[cnt.Kind] = map[string]int64{}
			}
			missing[cnt.Kind][cnt.Field] = cnt.Records
		}
	}
	return byKind, missing
}

// The counts' SQL predicates are the domain rule's mirror: for each gap field of a product and of a
// batch, one record that misses exactly that field is the domain's [field], counts as {field, 1}, and
// is what the product list's ?missing= filter finds.
//
// SQL-contract: CompletenessProductCounts / CompletenessBatchCounts against Product.MissingFields,
// Batch.MissingFields and ListProducts' missing filter.
func TestCompletenessCounts_Inventory_MatchTheDomain(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	counter := adapters.NewCompletenessCounts(pool, pg.NewTransactor(pool))
	reader := adapters.NewProductReader(pool, pg.NewTransactor(pool))
	listed := func(r *stockRig, missing string) []string {
		t.Helper()
		views, err := reader.ListProducts(r.ctx, r.tid, query.ProductListFilter{Missing: missing}, windowAt(fixedNow, 1), pagination.Cursor{}, 50)
		require.NoError(t, err)
		return viewIDs(views)
	}

	for _, field := range product.GapFields() {
		// arch-test:serial — integration cases run one at a time (ADR 0062); each seeds a company of its own.
		t.Run("product "+field, func(t *testing.T) {
			rig := newStockRig(t)
			rig.requireSchedule(t)
			spec := fullProductSpec()
			switch field {
			case product.FieldDosageForm:
				spec.DosageForm = ""
			case product.FieldPackSize:
				spec.PackSize = ""
			case product.FieldHSNCode:
				spec.HSNCode = ""
			case product.FieldGSTRate:
				spec.GSTRateID, spec.GSTRateBps = "", 0
			case product.FieldDrugSchedule:
				spec.DrugScheduleClassID = ""
			default:
				t.Fatalf("no case for product field %q", field)
			}
			p := rig.importedProduct(t, spec)
			require.NoError(t, rig.products.AddMany(rig.ctx, rig.tid, []*product.Product{p}))

			require.Equal(t, []string{field}, completeness.Fields(p.MissingFields(true)))
			totals, missing := countsByKind(t, counter, tenancy.ID(rig.tid))
			require.Equal(t, completeness.Total{Kind: completeness.KindProduct, Records: 1, Incomplete: 1}, totals[completeness.KindProduct])
			require.Equal(t, map[completeness.Kind]map[string]int64{completeness.KindProduct: {field: 1}}, missing)
			require.Equal(t, []string{p.ID().String()}, listed(rig, field))
		})
	}

	for _, field := range batch.GapFields() {
		// arch-test:serial — integration cases run one at a time (ADR 0062); each seeds a company of its own.
		t.Run("batch "+field, func(t *testing.T) {
			rig := newStockRig(t)
			rig.requireSchedule(t)
			p := rig.importedProduct(t, fullProductSpec())
			require.NoError(t, rig.products.AddMany(rig.ctx, rig.tid, []*product.Product{p}))
			spec := fullBatchSpec()
			numberless := false
			switch field {
			case batch.FieldBatchNumber:
				numberless = true
			case batch.FieldExpiryDate:
				spec.ExpiryDate = time.Time{}
			case batch.FieldMRP:
				spec.MRPPaise = nil
			case batch.FieldPurchasePrice:
				spec.PurchasePricePaise = nil
			case batch.FieldManufacturerName:
				spec.ManufacturerName = ""
			case batch.FieldManufacturingLicenceNumber:
				spec.ManufacturingLicenceNumber = ""
			case batch.FieldOpeningStock:
				spec.OpeningStockPending = "2.5"
			default:
				t.Fatalf("no case for batch field %q", field)
			}
			var b *batch.Batch
			if numberless {
				b = rig.numberlessBatch(t, p.ID(), "k|||", spec, 0)
			} else {
				b = rig.importedBatch(t, p.ID(), spec, 0)
			}

			require.Equal(t, []string{field}, completeness.Fields(b.MissingFields()))
			totals, missing := countsByKind(t, counter, tenancy.ID(rig.tid))
			require.Equal(t, completeness.Total{Kind: completeness.KindProduct, Records: 1}, totals[completeness.KindProduct])
			require.Equal(t, completeness.Total{Kind: completeness.KindBatch, Records: 1, Incomplete: 1}, totals[completeness.KindBatch])
			require.Equal(t, map[completeness.Kind]map[string]int64{completeness.KindBatch: {field: 1}}, missing)
			require.Equal(t, []string{p.ID().String()}, listed(rig, "batch."+field))
		})
	}
}

// The counts count records, not gaps: a product missing two fields is one incomplete product and one
// per field; a batch field counts the PRODUCTS with a batch missing it (the rows the product list's
// batch.<field> filter opens), so two incomplete batches of one product count it once, while the batch
// total and incomplete count batches.
//
// SQL-contract: CompletenessProductCounts' incomplete against its per-field counts, and
// CompletenessBatchCounts' per-field counts against ListProducts' batch.<field> filter.
func TestCompletenessCounts_Inventory_CountRecordsNotGaps(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	counter := adapters.NewCompletenessCounts(pool, pg.NewTransactor(pool))
	reader := adapters.NewProductReader(pool, pg.NewTransactor(pool))
	rig := newStockRig(t)

	complete := rig.importedProduct(t, fullProductSpec())
	twoGaps := fullProductSpec()
	twoGaps.DosageForm, twoGaps.HSNCode = "", ""
	gappy := rig.importedProduct(t, twoGaps)
	require.NoError(t, rig.products.AddMany(rig.ctx, rig.tid, []*product.Product{complete, gappy}))
	noMRP := fullBatchSpec()
	noMRP.MRPPaise = nil
	rig.importedBatch(t, complete.ID(), noMRP, 0)
	rig.importedBatch(t, complete.ID(), noMRP, 0)
	noMRPNoExpiry := noMRP
	noMRPNoExpiry.ExpiryDate = time.Time{}
	rig.importedBatch(t, gappy.ID(), noMRPNoExpiry, 0)

	totals, missing := countsByKind(t, counter, tenancy.ID(rig.tid))
	require.Equal(t, completeness.Total{Kind: completeness.KindProduct, Records: 2, Incomplete: 1}, totals[completeness.KindProduct])
	require.Equal(t, completeness.Total{Kind: completeness.KindBatch, Records: 3, Incomplete: 3}, totals[completeness.KindBatch])
	require.Equal(t, map[completeness.Kind]map[string]int64{
		completeness.KindProduct: {product.FieldDosageForm: 1, product.FieldHSNCode: 1},
		completeness.KindBatch:   {batch.FieldMRP: 2, batch.FieldExpiryDate: 1},
	}, missing)

	views, err := reader.ListProducts(rig.ctx, rig.tid, query.ProductListFilter{Missing: "batch." + batch.FieldMRP}, windowAt(fixedNow, 1), pagination.Cursor{}, 50)
	require.NoError(t, err)
	require.ElementsMatch(t, []string{complete.ID().String(), gappy.ID().String()}, viewIDs(views), "the batch.mrp list opens the products the count counts")
}

// The population: a missing drug schedule is a gap only while the company requires one (the
// domain's rule); an inactive product and the batches of one are not counted (the product list's
// default status, and what an inactive product blocks nothing the company still does).
//
// SQL-contract: CompletenessProductCounts' schedule_required argument and both statements' active
// products filter.
func TestCompletenessCounts_Inventory_Population(t *testing.T) {
	t.Parallel()
	pool := repoFixture(t)
	counter := adapters.NewCompletenessCounts(pool, pg.NewTransactor(pool))
	rig := newStockRig(t)

	noSchedule := fullProductSpec()
	noSchedule.DrugScheduleClassID = ""
	optional := rig.importedProduct(t, noSchedule)
	inactiveSpec := product.ImportSpec{Active: false}
	inactive := rig.importedProduct(t, inactiveSpec)
	require.NoError(t, rig.products.AddMany(rig.ctx, rig.tid, []*product.Product{optional, inactive}))
	rig.importedBatch(t, inactive.ID(), batch.ImportSpec{}, 0)

	require.Empty(t, optional.MissingFields(false), "no schedule required: the product misses nothing")
	totals, missing := countsByKind(t, counter, tenancy.ID(rig.tid))
	require.Equal(t, completeness.Total{Kind: completeness.KindProduct, Records: 1}, totals[completeness.KindProduct])
	require.Equal(t, completeness.Total{Kind: completeness.KindBatch}, totals[completeness.KindBatch])
	require.Empty(t, missing)

	rig.requireSchedule(t)
	totals, missing = countsByKind(t, counter, tenancy.ID(rig.tid))
	require.Equal(t, completeness.Total{Kind: completeness.KindProduct, Records: 1, Incomplete: 1}, totals[completeness.KindProduct])
	require.Equal(t, map[completeness.Kind]map[string]int64{completeness.KindProduct: {product.FieldDrugSchedule: 1}}, missing)
}
