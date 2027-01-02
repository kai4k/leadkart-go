package creditnote_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

func returned(batch string, qty int64, c creditnote.Condition) creditnote.Return {
	return creditnote.Return{BatchID: batch, Qty: qty, Condition: c}
}

// Returns are bounded by the units each batch shipped on the line, earlier notes included, and with no typed value they
// are valued at the line's taxable value over every unit, free ones too, adding up to the line to the paisa.
func TestPrice_Returns(t *testing.T) {
	t.Parallel()
	line := item("p1", "30049099", 3, 1000, 1800) // 30.00 over 3 billed + 4 free = 7 units
	line.FreeQuantity = 4
	line.Batches = []quotation.LineBatch{{BatchID: "a", BatchNumber: "A1", Quantity: 4}, {BatchID: "b", BatchNumber: "B1", Quantity: 3}}
	inv := issue(t, quotation.TaxBasis{CompanyState: "29", PlaceOfSupply: "29"}, line)

	first, err := creditnote.Price(inv, nil, []creditnote.LineRequest{{Line: 0, Returns: []creditnote.Return{
		returned("a", 1, creditnote.ConditionSaleable), returned("a", 2, creditnote.ConditionDamaged),
	}}}, rule)
	require.NoError(t, err)
	require.Equal(t, int64(1286), first.TaxablePaise, "3 of 7 units of 3000, rounded")
	require.Len(t, first.Lines[0].Returns, 2)
	existing := []*creditnote.CreditNote{note(t, inv, first, 1)}

	for name, tc := range map[string]struct {
		returns []creditnote.Return
		field   string
		want    error
	}{
		"past the batch": {[]creditnote.Return{returned("a", 2, creditnote.ConditionSaleable)}, "returns[0].qty", creditnote.ErrReturnExceedsShipped},
		"split past it":  {[]creditnote.Return{returned("a", 1, creditnote.ConditionSaleable), returned("a", 1, creditnote.ConditionExpired)}, "returns[1].qty", creditnote.ErrReturnExceedsShipped},
		"huge":           {[]creditnote.Return{returned("a", 1<<62, creditnote.ConditionSaleable)}, "returns[0].qty", creditnote.ErrReturnExceedsShipped},
		"other batch":    {[]creditnote.Return{returned("c", 1, creditnote.ConditionSaleable)}, "returns[0].batch_id", creditnote.ErrBatchNotOnLine},
		"no quantity":    {[]creditnote.Return{returned("b", 0, creditnote.ConditionSaleable)}, "returns[0].qty", creditnote.ErrInvalid},
		"unknown state":  {[]creditnote.Return{returned("b", 1, "lost")}, "returns[0].condition", creditnote.ErrInvalid},
	} {
		_, err := creditnote.Price(inv, existing, []creditnote.LineRequest{{Line: 0, Returns: tc.returns}}, rule)
		require.ErrorIs(t, err, tc.want, name)
		le, ok := creditnote.IsLineError(err)
		require.True(t, ok, name)
		require.Equal(t, tc.field, le.Field, name)
	}

	rest, err := creditnote.Price(inv, existing, []creditnote.LineRequest{{Line: 0, Returns: []creditnote.Return{
		returned("a", 1, creditnote.ConditionSaleable), returned("b", 3, creditnote.ConditionExpired),
	}}}, rule)
	require.NoError(t, err)
	require.Equal(t, int64(3000), first.TaxablePaise+rest.TaxablePaise, "every unit back is the whole line")
}

// An opening bill has no invoice line: each return is priced at the typed unit value, taxed on the basis given.
func TestPriceOpening(t *testing.T) {
	t.Parallel()
	basis := quotation.TaxBasis{CompanyState: "29", PlaceOfSupply: "27"}
	ask := creditnote.OpeningReturn{ProductID: "p", HSN: "30049099", GSTRateBps: 1800, Return: returned("b", 5, creditnote.ConditionExpired), UnitTaxablePaise: 100}
	c, err := creditnote.PriceOpening([]creditnote.OpeningReturn{ask}, basis, rule)
	require.NoError(t, err)
	require.Equal(t, quotation.Tax{IGST: 90}, c.Tax)
	require.Equal(t, int64(590), c.AmountPaise)
	require.Equal(t, [2]int64{5, 5}, [2]int64{c.Lines[0].Units, c.Lines[0].BilledUnits})
	require.Equal(t, [2]int64{5, 5}, [2]int64{c.Lines[0].Units, c.Lines[0].BilledUnits})

	ask.UnitTaxablePaise = 1 << 62
	_, err = creditnote.PriceOpening([]creditnote.OpeningReturn{ask}, basis, rule)
	le, ok := creditnote.IsLineError(err)
	require.True(t, ok)
	require.Equal(t, "unit_taxable_paise", le.Field)

	for _, notASlab := range []int32{-1, 1200} {
		ask.UnitTaxablePaise, ask.GSTRateBps = 100, notASlab
		_, err = creditnote.PriceOpening([]creditnote.OpeningReturn{ask}, basis, rule)
		le, ok = creditnote.IsLineError(err)
		require.True(t, ok, "rate %d", notASlab)
		require.Equal(t, "gst_rate_bps", le.Field)
	}
}

// The value of returned goods is the units' own: a typed value beside them is refused.
func TestPrice_ATypedValueBesideReturnsIsRefused(t *testing.T) {
	t.Parallel()
	inv := issue(t, quotation.TaxBasis{CompanyState: "29", PlaceOfSupply: "29"}, shipped(item("p1", "30049099", 3, 1000, 1800), 3))

	_, err := creditnote.Price(inv, nil, []creditnote.LineRequest{{Line: 0, TaxablePaise: 1, Returns: []creditnote.Return{returned("a", 1, creditnote.ConditionSaleable)}}}, rule)

	require.ErrorIs(t, err, creditnote.ErrInvalid)
	le, ok := creditnote.IsLineError(err)
	require.True(t, ok)
	require.Empty(t, le.Field)
}

// Goods still come back after price corrections used up the line's value: the note carries the units and no money.
func TestPrice_ReturnsAfterTheValueIsGoneAreZeroValueLines(t *testing.T) {
	t.Parallel()
	inv := issue(t, quotation.TaxBasis{CompanyState: "29", PlaceOfSupply: "29"}, shipped(item("p1", "30049099", 3, 1000, 1800), 3))
	corrected, err := creditnote.Price(inv, nil, []creditnote.LineRequest{{Line: 0, TaxablePaise: 3000}}, rule)
	require.NoError(t, err)
	existing := []*creditnote.CreditNote{note(t, inv, corrected, 1)}

	c, err := creditnote.Price(inv, existing, []creditnote.LineRequest{{Line: 0, Returns: []creditnote.Return{returned("a", 2, creditnote.ConditionSaleable)}}}, rule)

	require.NoError(t, err)
	require.Zero(t, c.AmountPaise)
	require.Equal(t, int64(2), c.Lines[0].Units)
	note(t, inv, c, 2)
}

// Every returned unit is on its line, and the billed ones among them are the line's share: 3 billed over 7 units.
func TestPrice_LinesCarryTheUnitsAndTheBilledOnes(t *testing.T) {
	t.Parallel()
	line := shipped(item("p1", "30049099", 3, 1000, 1800), 7)
	line.FreeQuantity = 4
	inv := issue(t, quotation.TaxBasis{CompanyState: "29", PlaceOfSupply: "29"}, line)
	first, err := creditnote.Price(inv, nil, []creditnote.LineRequest{{Line: 0, Returns: []creditnote.Return{returned("a", 3, creditnote.ConditionSaleable)}}}, rule)
	require.NoError(t, err)
	require.Equal(t, [2]int64{3, 1}, [2]int64{first.Lines[0].Units, first.Lines[0].BilledUnits})
	existing := []*creditnote.CreditNote{note(t, inv, first, 1)}

	for name, writtenOff := range map[string]int64{"nothing written off": 0, "all of it written off": inv.GrandTotalPaise()} {
		cancelled, err := creditnote.CancellationCredit(inv, existing, writtenOff, rule)
		require.NoError(t, err, name)
		require.Len(t, cancelled.Lines, 1, name)
		require.Equal(t, [2]int64{4, 2}, [2]int64{cancelled.Lines[0].Units, cancelled.Lines[0].BilledUnits}, name)
		note(t, inv, cancelled, 2)
	}
}

// shipped puts units of item on batch "a".
func shipped(it quotation.LineItem, units int64) quotation.LineItem {
	it.Batches = []quotation.LineBatch{{BatchID: "a", BatchNumber: "A1", Quantity: units}}
	return it
}
