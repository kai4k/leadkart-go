//go:build integration

// arch-test:no-timeout-needed — every call uses t.Context() against the package's shared testcontainer,
// whose startup is bounded in TestMain.
// arch-test:no-synctest — testcontainers Postgres can't be virtualised by synctest.

package adapters_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/purchase/adapters"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/openingpayable"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/supplier"
)

// The counts' SQL predicates are the domain rule's mirror: for each supplier gap field, one imported
// supplier that misses exactly that field is the domain's [field], counts as {field, 1}, and is what the
// supplier list's ?missing= filter finds.
//
// SQL-contract: CompletenessSupplierCounts against Supplier.MissingFields and ListSuppliersPage's
// missing filter.
func TestCompletenessCounts_Purchase_MatchTheDomain(t *testing.T) {
	t.Parallel()
	pool := purchasePool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewSupplierRepository(pool, tx)
	reader := adapters.SupplierReader{Reader: adapters.NewReader(pool, tx)}
	counter := adapters.NewCompletenessCounts(pool, tx)

	for _, field := range supplier.GapFields() {
		// arch-test:serial — integration cases run one at a time (ADR 0062); each seeds a company of its own.
		t.Run(field, func(t *testing.T) {
			ctx := t.Context()
			tid := tenant.ID(ids.NewV7().String())
			d := supplier.Details{Name: "Nemo Labs", Kind: supplier.KindManufacturer, StateCode: "27", DrugLicence: "MH-DL-20B-0001", MfgLicence: "MH-MFG-0001"}
			switch field {
			case supplier.FieldState:
				d.Kind, d.StateCode = supplier.KindPacking, ""
			case supplier.FieldDrugLicence:
				d.Kind, d.DrugLicence, d.MfgLicence = supplier.KindSupplier, "", ""
			case supplier.FieldMfgLicence:
				d.MfgLicence = ""
			default:
				t.Fatalf("no case for supplier field %q", field)
			}
			s, err := supplier.NewImported(supplier.NewInput{ID: supplier.ID(ids.NewV7().String()), TenantID: tid, Operator: uuid.New(),
				Details: d, Now: supplierImportedAt}, anOrigin())
			require.NoError(t, err)
			require.NoError(t, repo.Add(ctx, s))

			require.Equal(t, []string{field}, completeness.Fields(s.MissingFields()))
			totals, counts, err := counter.Counts(ctx, tenancy.ID(tid))
			require.NoError(t, err)
			require.Equal(t, []completeness.Total{{Kind: completeness.KindSupplier, Records: 1, Incomplete: 1}}, totals)
			require.Equal(t, map[string]int64{field: 1}, nonZero(counts))
			page, err := reader.ListPage(ctx, tid, query.SupplierFilter{Missing: field}, query.Page{PageSize: 50})
			require.NoError(t, err)
			require.Len(t, page.Items, 1)
			require.Equal(t, s.ID().String(), page.Items[0].ID)
		})
	}
}

// The population: the company's active suppliers. An inactive supplier is not counted (no goods are
// received from it) though it misses licences, an active one missing both of its kind's licences is one
// incomplete supplier and one per licence (the rows ?missing=<field>&active=active opens), and a packing
// supplier, which needs no licence, is complete.
//
// SQL-contract: CompletenessSupplierCounts' active filter and its per-kind licence rule, against
// ListPage's missing and active filters.
func TestCompletenessCounts_Purchase_Population(t *testing.T) {
	t.Parallel()
	pool := purchasePool(t)
	tx := pg.NewTransactor(pool)
	repo := adapters.NewSupplierRepository(pool, tx)
	reader := adapters.SupplierReader{Reader: adapters.NewReader(pool, tx)}
	ctx := t.Context()
	tid := tenant.ID(ids.NewV7().String())
	var activeMaker string
	for _, in := range []supplier.NewInput{
		{Details: supplier.Details{Name: "Old Maker", Kind: supplier.KindManufacturer, StateCode: "27"}, Inactive: true},
		{Details: supplier.Details{Name: "New Maker", Kind: supplier.KindManufacturer, StateCode: "27"}},
		{Details: supplier.Details{Name: "Box Co", Kind: supplier.KindPacking, StateCode: "27"}},
	} {
		in.ID, in.TenantID, in.Operator, in.Now = supplier.ID(ids.NewV7().String()), tid, uuid.New(), supplierImportedAt
		s, err := supplier.NewImported(in, anOrigin())
		require.NoError(t, err)
		require.NoError(t, repo.Add(ctx, s))
		if !in.Inactive && in.Details.Kind == supplier.KindManufacturer {
			activeMaker = s.ID().String()
		}
	}

	totals, counts, err := adapters.NewCompletenessCounts(pool, tx).Counts(ctx, tenancy.ID(tid))
	require.NoError(t, err)
	require.Equal(t, []completeness.Total{{Kind: completeness.KindSupplier, Records: 2, Incomplete: 1}}, totals)
	require.Equal(t, map[string]int64{supplier.FieldDrugLicence: 1, supplier.FieldMfgLicence: 1}, nonZero(counts))
	for _, field := range []string{supplier.FieldDrugLicence, supplier.FieldMfgLicence} {
		page, err := reader.ListPage(ctx, tid, query.SupplierFilter{Missing: field, Active: "active"}, query.Page{PageSize: 50})
		require.NoError(t, err)
		require.Len(t, page.Items, 1, field)
		require.Equal(t, activeMaker, page.Items[0].ID, field)
	}
}

// nonZero is the counted fields some record misses.
func nonZero(counts []completeness.Count) map[string]int64 {
	out := map[string]int64{}
	for _, c := range counts {
		if c.Records > 0 {
			out[c.Field] = c.Records
		}
	}
	return out
}

// The opening payables' counts mirror the domain (lane OA round 1): the open opening payables the payables
// list shows are the kind's records, and the bills among them imported without a number (the domain's
// bill_number gap) are its incomplete ones and the rows ?missing=bill_number opens. A paid bill and an
// on-account payment (a credit, never listed) are neither.
//
// SQL-contract: CompletenessOpeningPayableCounts against OpeningPayable.MissingFields and ListPayablesPage's
// missing_bill_number filter.
func TestCompletenessCounts_OpeningPayables_MatchTheDomain(t *testing.T) {
	t.Parallel()
	b := newOpeningBooks(t)
	ctx := t.Context()
	billDate := time.Date(2026, 4, 10, 0, 0, 0, 0, time.UTC)
	post := func(kind openingpayable.Kind, number string, open int64) *openingpayable.OpeningPayable {
		o, err := openingpayable.New(openingpayable.NewInput{
			ID: openingpayable.ID(ids.NewV7().String()), TenantID: b.tid, SupplierID: b.supplier.String(), Kind: kind, Number: number,
			BillDate: billDate, OpenPaise: open, ImportID: ids.NewV7().String(), Actor: b.actor, Now: time.Now().UTC(),
		})
		require.NoError(t, err)
		require.NoError(t, b.openings.AddMany(ctx, b.tid, []*openingpayable.OpeningPayable{o}))
		return o
	}
	gap := post(openingpayable.KindBill, "", 30_000)
	post(openingpayable.KindBill, "SB-1", 30_000)
	post(openingpayable.KindDifference, "", 30_000)
	post(openingpayable.KindOnAccount, "", -10_000)

	require.Equal(t, []string{openingpayable.FieldBillNumber}, completeness.Fields(gap.MissingFields()))
	totals, counts, err := adapters.NewOpeningPayableCompletenessCounts(purchasePool(t), b.tx).Counts(ctx, tenancy.ID(b.tid))
	require.NoError(t, err)
	require.Equal(t, []completeness.Total{{Kind: completeness.KindOpeningPayable, Records: 3, Incomplete: 1}}, totals)
	require.Equal(t, []completeness.Count{{Kind: completeness.KindOpeningPayable, Field: openingpayable.FieldBillNumber, Records: 1}}, counts)

	bills := adapters.BillReader{Reader: b.reader}
	today := time.Date(2026, 6, 20, 0, 0, 0, 0, time.UTC)
	all, err := bills.Payables(ctx, b.tid, query.PayablesFilter{Today: today}, query.Page{PageSize: 50})
	require.NoError(t, err)
	require.Len(t, all.Items, 3, "the records are the rows the list shows")
	gaps, err := bills.Payables(ctx, b.tid, query.PayablesFilter{Today: today, Missing: openingpayable.FieldBillNumber}, query.Page{PageSize: 50})
	require.NoError(t, err)
	require.Len(t, gaps.Items, 1)
	require.Equal(t, gap.ID().String(), gaps.Items[0].ID)
}
