package quotation_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

// rule is the GST rule the app layer injects: the buy side's common/gsttax.
var rule = gsttax.Sales{}

// PUR-I26: the sales documents use the buy side's one GST rule (common/gsttax): each head worked out
// on its own and rounded half up per line, IGST between states and CGST + SGST within one, and the
// total rounded to the rupee where the company asks for it (invoice.round_off).
func TestComputeTotals(t *testing.T) {
	t.Parallel()
	items := []quotation.LineItem{
		// 1 x 35.10 at 1%: within the state 0.18 + 0.18, between states 0.35
		{ProductID: "p1", SKU: "A", Quantity: 1, UnitSalePaise: 3510, GstRateBps: 100},
		// 3 x 3.33 = 9.99 at 12%: within 0.60 + 0.60 (59.94 per head), between 1.20 (119.88)
		{ProductID: "p2", SKU: "B", Quantity: 3, UnitSalePaise: 333, GstRateBps: 1200},
	}
	for name, tc := range map[string]struct {
		basis quotation.TaxBasis
		want  quotation.Totals
	}{
		"within the state": {
			quotation.TaxBasis{CompanyState: "29", PlaceOfSupply: "29"},
			quotation.Totals{SubtotalPaise: 4509, Tax: quotation.Tax{CGST: 78, SGST: 78}, GrandTotalPaise: 4665},
		},
		"between states": {
			quotation.TaxBasis{CompanyState: "29", PlaceOfSupply: "27"},
			quotation.Totals{SubtotalPaise: 4509, Tax: quotation.Tax{IGST: 155}, GrandTotalPaise: 4664},
		},
		"unknown company state is a supply within the state": {
			quotation.TaxBasis{PlaceOfSupply: "27"},
			quotation.Totals{SubtotalPaise: 4509, Tax: quotation.Tax{CGST: 78, SGST: 78}, GrandTotalPaise: 4665},
		},
		"nothing known: within the state": {
			quotation.TaxBasis{},
			quotation.Totals{SubtotalPaise: 4509, Tax: quotation.Tax{CGST: 78, SGST: 78}, GrandTotalPaise: 4665},
		},
		"rounded to the rupee": {
			quotation.TaxBasis{CompanyState: "29", PlaceOfSupply: "27", RoundOff: true},
			quotation.Totals{SubtotalPaise: 4509, Tax: quotation.Tax{IGST: 155}, RoundOffPaise: 36, GrandTotalPaise: 4700},
		},
		"rounded down to the rupee": {
			quotation.TaxBasis{CompanyState: "29", PlaceOfSupply: "29", RoundOff: true},
			quotation.Totals{SubtotalPaise: 4509, Tax: quotation.Tax{CGST: 78, SGST: 78}, RoundOffPaise: 35, GrandTotalPaise: 4700},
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
	_, err := quotation.ComputeTotals([]quotation.LineItem{{ProductID: "p", SKU: "A", Quantity: 1, UnitSalePaise: 100, GstRateBps: 4001}}, quotation.TaxBasis{}, rule)
	require.ErrorIs(t, err, quotation.ErrInvalid)
	_, err = quotation.ComputeTotals([]quotation.LineItem{{ProductID: "p", SKU: "A", Quantity: 1, UnitSalePaise: 100, GstRateBps: 4000}}, quotation.TaxBasis{}, rule)
	require.NoError(t, err, "GST 2.0's 40% slab")
	_, err = quotation.ComputeTotals(nil, quotation.TaxBasis{}, nil)
	require.ErrorIs(t, err, quotation.ErrNoTaxRule)
}

// The place of supply is the customer's state; a lead that names none is taxed where the company is.
func TestNewTaxBasis(t *testing.T) {
	t.Parallel()
	b, err := quotation.NewTaxBasis("29", "27", true)
	require.NoError(t, err)
	require.Equal(t, quotation.TaxBasis{CompanyState: "29", PlaceOfSupply: "27", RoundOff: true}, b)
	require.True(t, b.Interstate())

	b, err = quotation.NewTaxBasis("29", "", false)
	require.NoError(t, err)
	require.Equal(t, "29", b.PlaceOfSupply, "no customer state: the company's own")
	require.False(t, b.Interstate())

	b, err = quotation.NewTaxBasis("", "27", false)
	require.NoError(t, err)
	require.Equal(t, quotation.TaxBasis{PlaceOfSupply: "27"}, b)
	require.False(t, b.Interstate(), "a company without a GSTIN has no state to compare")

	for _, bad := range [][2]string{{"2", "29"}, {"29", "KA"}, {"AB", ""}} {
		_, err := quotation.NewTaxBasis(bad[0], bad[1], false)
		require.ErrorIs(t, err, quotation.ErrInvalid, bad)
	}
}
