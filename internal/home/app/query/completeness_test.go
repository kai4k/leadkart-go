package query_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/home/app/query"
)

const completenessTenant = tenancy.ID("0190a000-0000-7000-8000-00000000c0de")

type fakeCounter struct {
	totals []completeness.Total
	counts []completeness.Count
	err    error
	asked  tenancy.ID
}

func (f *fakeCounter) Counts(_ context.Context, tenantID tenancy.ID) ([]completeness.Total, []completeness.Count, error) {
	f.asked = tenantID
	return f.totals, f.counts, f.err
}

type fakeToFix struct {
	rows map[string]int64
	err  error
}

func (f fakeToFix) ToFix(context.Context, tenancy.ID) (map[string]int64, error) { return f.rows, f.err }

type fakeCompany struct {
	gaps []completeness.Gap
	err  error
}

func (f fakeCompany) CompanyGaps(context.Context, tenancy.ID) ([]completeness.Gap, error) {
	return f.gaps, f.err
}

func inventoryCounter() *fakeCounter {
	return &fakeCounter{
		totals: []completeness.Total{{Kind: completeness.KindProduct, Records: 1141, Incomplete: 640}, {Kind: completeness.KindBatch, Records: 1460, Incomplete: 0}},
		counts: []completeness.Count{
			{Kind: completeness.KindProduct, Field: "dosage_form", Records: 612},
			{Kind: completeness.KindProduct, Field: "pack_size", Records: 0},
			{Kind: completeness.KindProduct, Field: "hsn_code", Records: 30},
			{Kind: completeness.KindProduct, Field: "gst_rate", Records: 12},
			{Kind: completeness.KindProduct, Field: "drug_schedule", Records: 700},
		},
	}
}

// Every module's counts land in one view: per kind (in the order the modules are wired) its records and
// how many are incomplete; and ONE list of every field some record misses, across kinds, in the global
// order Go owns (preflight m9: the web keeps it): blocking fields first, then the most missed, then the
// kind's order, then the field. A field no record misses is left out; each says what it blocks from the
// one gap table (completeness.GapOf). The open inbox rows per kind follow, most first, and the
// company's own gaps, blocking first.
func TestCompleteness_ComposesEveryModule(t *testing.T) {
	t.Parallel()
	inv := inventoryCounter()
	purchase := &fakeCounter{totals: []completeness.Total{{Kind: completeness.KindSupplier, Records: 95, Incomplete: 3}},
		counts: []completeness.Count{{Kind: completeness.KindSupplier, Field: "drug_licence", Records: 3}}}
	crm := &fakeCounter{totals: []completeness.Total{{Kind: completeness.KindCustomer, Records: 620, Incomplete: 40}},
		counts: []completeness.Count{
			{Kind: completeness.KindCustomer, Field: "phone", Records: 30},
			{Kind: completeness.KindCustomer, Field: "address", Records: 900},
		}}
	h := query.NewCompletenessHandler(query.CompletenessDeps{
		Counters: []query.CompletenessCounter{inv, purchase, crm},
		ToFix:    fakeToFix{rows: map[string]int64{"products": 12, "opening_bills": 40, "suppliers": 12}},
		Company: fakeCompany{gaps: []completeness.Gap{
			completeness.GapOf(completeness.KindCompany, "pan"), completeness.GapOf(completeness.KindCompany, "gstin"),
		}},
	})

	got, err := h.Handle(t.Context(), completenessTenant)
	require.NoError(t, err)
	require.Equal(t, completenessTenant, inv.asked)
	quotingInvoicing := []completeness.Action{completeness.ActionQuoting, completeness.ActionInvoicing}
	require.Equal(t, query.CompletenessView{
		Kinds: []query.KindCompleteness{
			{Kind: completeness.KindProduct, Total: 1141, Incomplete: 640},
			{Kind: completeness.KindBatch, Total: 1460, Incomplete: 0},
			{Kind: completeness.KindSupplier, Total: 95, Incomplete: 3},
			{Kind: completeness.KindCustomer, Total: 620, Incomplete: 40},
		},
		Fields: []query.FieldCompleteness{
			{Kind: completeness.KindCustomer, Field: "address", Records: 900, Blocks: []completeness.Action{completeness.ActionDispatch}},
			{Kind: completeness.KindProduct, Field: "hsn_code", Records: 30, Blocks: quotingInvoicing},
			{Kind: completeness.KindCustomer, Field: "phone", Records: 30, Blocks: []completeness.Action{completeness.ActionCalling}},
			{Kind: completeness.KindProduct, Field: "gst_rate", Records: 12, Blocks: []completeness.Action{completeness.ActionQuoting, completeness.ActionInvoicing, completeness.ActionPurchasing}},
			{Kind: completeness.KindSupplier, Field: "drug_licence", Records: 3, Blocks: []completeness.Action{completeness.ActionReceivingGoods}},
			{Kind: completeness.KindProduct, Field: "drug_schedule", Records: 700, Blocks: []completeness.Action{}},
			{Kind: completeness.KindProduct, Field: "dosage_form", Records: 612, Blocks: []completeness.Action{}},
		},
		ToFix: []query.ToFixCompleteness{{Kind: "opening_bills", Rows: 40}, {Kind: "products", Rows: 12}, {Kind: "suppliers", Rows: 12}},
		Company: []completeness.Gap{
			{Field: "gstin", Blocks: []completeness.Action{completeness.ActionQuoting, completeness.ActionInvoicing, completeness.ActionPurchasing}},
			{Field: "pan", Blocks: []completeness.Action{}},
		},
	}, got)
}

// A company with nothing to fix answers empty lists, never null.
func TestCompleteness_NothingMissingIsEmptyNotNil(t *testing.T) {
	t.Parallel()
	h := query.NewCompletenessHandler(query.CompletenessDeps{
		Counters: []query.CompletenessCounter{&fakeCounter{totals: []completeness.Total{{Kind: completeness.KindCustomer}}}},
		ToFix:    fakeToFix{}, Company: fakeCompany{},
	})
	got, err := h.Handle(t.Context(), completenessTenant)
	require.NoError(t, err)
	require.Equal(t, query.CompletenessView{
		Kinds:   []query.KindCompleteness{{Kind: completeness.KindCustomer}},
		Fields:  []query.FieldCompleteness{},
		ToFix:   []query.ToFixCompleteness{},
		Company: []completeness.Gap{},
	}, got)
}

// One failing read fails the answer (a partial picture would read as "complete").
func TestCompleteness_AFailingReadFailsTheAnswer(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	for name, d := range map[string]query.CompletenessDeps{
		"counter": {Counters: []query.CompletenessCounter{&fakeCounter{err: boom}}, ToFix: fakeToFix{}, Company: fakeCompany{}},
		"to fix":  {Counters: []query.CompletenessCounter{inventoryCounter()}, ToFix: fakeToFix{err: boom}, Company: fakeCompany{}},
		"company": {Counters: []query.CompletenessCounter{inventoryCounter()}, ToFix: fakeToFix{}, Company: fakeCompany{err: boom}},
		"a count without its kind's total": {Counters: []query.CompletenessCounter{&fakeCounter{
			counts: []completeness.Count{{Kind: completeness.KindBatch, Field: "mrp", Records: 1}},
		}}, ToFix: fakeToFix{}, Company: fakeCompany{}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := query.NewCompletenessHandler(d).Handle(t.Context(), completenessTenant)
			require.Error(t, err)
		})
	}
}
