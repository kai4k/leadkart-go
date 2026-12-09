package quotation_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation/quotationtest"
)

// rule is the GST rule the app layer injects: the buy side's common/gsttax.
var rule = gsttax.Sales{}

// PUR-I26: the sales documents use the buy side's one GST rule (common/gsttax): each head worked out
// on its own and rounded half up per line, IGST between states and CGST + SGST within one, and the
// total rounded to the rupee where the company asks for it (invoice.round_off).
func TestComputeTotals(t *testing.T) {
	t.Parallel()
	items := []quotation.LineItem{
		// 1 x 35.30 at 5%: within the state 0.88 + 0.88 (88.25 per head), between states 1.77 (176.5)
		{ProductID: "p1", SKU: "A", Quantity: 1, UnitSalePaise: 3530, GstRateBps: 500},
		// 3 x 3.33 = 9.99 at 18%: within 0.90 + 0.90 (89.91 per head), between 1.80 (179.82)
		{ProductID: "p2", SKU: "B", Quantity: 3, UnitSalePaise: 333, GstRateBps: 1800},
	}
	for name, tc := range map[string]struct {
		basis quotation.TaxBasis
		want  quotation.Totals
	}{
		"within the state": {
			quotation.TaxBasis{CompanyState: "29", PlaceOfSupply: "29"},
			quotation.Totals{SubtotalPaise: 4529, Tax: quotation.Tax{CGST: 178, SGST: 178}, GrandTotalPaise: 4885},
		},
		"between states": {
			quotation.TaxBasis{CompanyState: "29", PlaceOfSupply: "27"},
			quotation.Totals{SubtotalPaise: 4529, Tax: quotation.Tax{IGST: 357}, GrandTotalPaise: 4886},
		},
		"rounded to the rupee": {
			quotation.TaxBasis{CompanyState: "29", PlaceOfSupply: "27", RoundOff: true},
			quotation.Totals{SubtotalPaise: 4529, Tax: quotation.Tax{IGST: 357}, RoundOffPaise: 14, GrandTotalPaise: 4900},
		},
		"rounded up to the rupee within the state": {
			quotation.TaxBasis{CompanyState: "29", PlaceOfSupply: "29", RoundOff: true},
			quotation.Totals{SubtotalPaise: 4529, Tax: quotation.Tax{CGST: 178, SGST: 178}, RoundOffPaise: 15, GrandTotalPaise: 4900},
		},
	} {
		got, err := quotation.ComputeTotals(items, tc.basis, rule)
		require.NoError(t, err, name)
		require.Equal(t, tc.want, got, name)
		require.Equal(t, got.SubtotalPaise+got.TaxPaise()+got.RoundOffPaise, got.GrandTotalPaise, name)
	}
}

func TestComputeTotals_RefusesARateTheTaxRuleDoesNotKnowAndNeedsTheRule(t *testing.T) {
	t.Parallel()
	for _, rate := range []int32{4001, 1200, 2800} {
		_, err := quotation.ComputeTotals([]quotation.LineItem{{ProductID: "p", SKU: "A", Quantity: 1, UnitSalePaise: 100, GstRateBps: rate}}, quotationtest.Within, rule)
		require.ErrorIs(t, err, quotation.ErrInvalid, "rate %d", rate)
	}
	_, err := quotation.ComputeTotals([]quotation.LineItem{{ProductID: "p", SKU: "A", Quantity: 1, UnitSalePaise: 100, GstRateBps: 4000}}, quotationtest.Within, rule)
	require.NoError(t, err, "GST 2.0's 40% slab")
	_, err = quotation.ComputeTotals(nil, quotationtest.Within, nil)
	require.ErrorIs(t, err, quotation.ErrNoTaxRule)
}

// GOR-I1, GOR-I2: the place of supply is the customer's recorded state and the company's state is its
// GSTIN's; neither is ever inferred. A company without a GSTIN, or a customer without a state, is
// refused by name, and no totals are worked out on such a basis.
func TestNewTaxBasis(t *testing.T) {
	t.Parallel()
	b, err := quotation.NewTaxBasis("29", "27", true)
	require.NoError(t, err)
	require.Equal(t, quotation.TaxBasis{CompanyState: "29", PlaceOfSupply: "27", RoundOff: true}, b)
	require.True(t, b.Interstate())

	b, err = quotation.NewTaxBasis("29", "29", false)
	require.NoError(t, err)
	require.False(t, b.Interstate())

	_, err = quotation.NewTaxBasis("29", "", false)
	require.ErrorIs(t, err, quotation.ErrInvalid, "no customer state: never the company's own")
	_, err = quotation.NewTaxBasis("", "27", false)
	require.ErrorIs(t, err, quotation.ErrInvalid, "no company state: no GST")
	_, err = quotation.NewTaxBasis("", "", false)
	require.ErrorIs(t, err, quotation.ErrInvalid)

	for _, bad := range [][2]string{{"2", "29"}, {"29", "KA"}, {"AB", "29"}} {
		_, err := quotation.NewTaxBasis(bad[0], bad[1], false)
		require.ErrorIs(t, err, quotation.ErrInvalid, bad)
	}

	items := []quotation.LineItem{{ProductID: "p", SKU: "A", Quantity: 1, UnitSalePaise: 100, GstRateBps: 500}}
	for _, basis := range []quotation.TaxBasis{{PlaceOfSupply: "27"}, {CompanyState: "29"}, {}} {
		_, err := quotation.ComputeTotals(items, basis, rule)
		require.ErrorIs(t, err, quotation.ErrInvalid, "%+v", basis)
	}
}

var (
	seller = quotation.Seller{ID: "t1", Name: "Medisun Pharma", GSTState: "29", HasState: true}
	buyer  = quotation.Buyer{LeadID: "l1", Name: "City Medicos", State: "27"}
)

// A quotation is taxed between the company's GSTIN state and the customer's recorded state; a party
// missing either answers the missing field of quoting, the customer's on customer_lead_id. The
// company's recorded address state is not needed to quote.
func TestQuoteBasis(t *testing.T) {
	t.Parallel()
	b, err := quotation.QuoteBasis(quotation.Seller{ID: "t1", Name: "Medisun Pharma", GSTState: "29"}, buyer, true)
	require.NoError(t, err)
	require.Equal(t, quotation.TaxBasis{CompanyState: "29", PlaceOfSupply: "27", RoundOff: true}, b)

	noGSTIN := seller
	noGSTIN.GSTState = ""
	_, err = quotation.QuoteBasis(noGSTIN, buyer, false)
	var m *completeness.MissingError
	require.ErrorAs(t, err, &m)
	require.Equal(t, completeness.MissingError{Kind: "company", RecordID: "t1", RecordName: "Medisun Pharma", Field: "gstin", Action: "quoting"}, *m)

	noState := buyer
	noState.State = ""
	_, err = quotation.QuoteBasis(seller, noState, false)
	require.ErrorAs(t, err, &m)
	require.Equal(t, completeness.MissingError{Kind: "customer", RecordID: "l1", RecordName: "City Medicos", Field: "state_code", Action: "quoting", Path: "customer_lead_id"}, *m)
}

// Invoicing needs, in this order, the company's GSTIN, the company's state and the buyer's state.
func TestCheckInvoiceParties(t *testing.T) {
	t.Parallel()
	require.NoError(t, quotation.CheckInvoiceParties(seller, buyer))
	noState := buyer
	noState.State = ""
	cases := map[string]struct {
		s    quotation.Seller
		b    quotation.Buyer
		want completeness.MissingError
	}{
		"no GSTIN (and nothing else)": {quotation.Seller{ID: "t1", Name: "Medisun Pharma"}, noState,
			completeness.MissingError{Kind: "company", RecordID: "t1", RecordName: "Medisun Pharma", Field: "gstin", Action: "invoicing"}},
		"no company state": {quotation.Seller{ID: "t1", Name: "Medisun Pharma", GSTState: "29"}, noState,
			completeness.MissingError{Kind: "company", RecordID: "t1", RecordName: "Medisun Pharma", Field: "state", Action: "invoicing"}},
		"no buyer state": {seller, noState,
			completeness.MissingError{Kind: "customer", RecordID: "l1", RecordName: "City Medicos", Field: "state_code", Action: "invoicing"}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var m *completeness.MissingError
			require.ErrorAs(t, quotation.CheckInvoiceParties(c.s, c.b), &m)
			require.Equal(t, c.want, *m)
		})
	}
}
