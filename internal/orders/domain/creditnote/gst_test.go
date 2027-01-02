package creditnote_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber/invoicenumbertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

// rule is the sales tax rule the app layer injects (common/gsttax).
var rule = gsttax.Sales{}

// issue makes an invoice of items on basis, with the totals the rule gives.
func issue(t *testing.T, basis quotation.TaxBasis, items ...quotation.LineItem) *invoice.Invoice {
	t.Helper()
	totals, err := quotation.ComputeTotals(items, basis, rule)
	require.NoError(t, err)
	inv, err := invoice.New(invoice.NewInput{
		Seller: invoice.Seller{GSTIN: "29ABCDE1234F1Z5"},
		ID:     invoice.ID(ids.NewV7().String()), TenantID: tenancy.ID(ids.NewV7().String()), OrderID: order.ID(ids.NewV7().String()),
		Buyer:  invoice.Buyer{LeadID: ids.NewV7().String(), Name: "City Medicos"},
		Number: invoicenumbertest.Number(invoicenumber.KindInvoice, "2026-27", 1), LineItems: items, TaxBasis: basis, Totals: totals, TaxRule: rule,
		IssuedAt: fixedNow(), Issuer: invoice.Issuer{MembershipID: memberid.ID(ids.NewV7().String())}, TermsDays: 30, DueOn: time.Date(2026, 6, 25, 0, 0, 0, 0, time.UTC),
	})
	require.NoError(t, err)
	return inv
}

func item(product, hsn string, qty int32, unit int64, rate int32) quotation.LineItem {
	return quotation.LineItem{ProductID: product, SKU: "S-" + product, Quantity: qty, UnitSalePaise: unit, GstRateBps: rate, HSN: hsn}
}

// note stores a priced credit as a credit note on the invoice.
func note(t *testing.T, inv *invoice.Invoice, c creditnote.Credit, seq int64) *creditnote.CreditNote {
	t.Helper()
	n, err := creditnote.New(creditnote.NewInput{
		ID: creditnote.ID(ids.NewV7().String()), TenantID: inv.TenantID(), InvoiceID: inv.ID(),
		Number: invoicenumbertest.Number(invoicenumber.KindCreditNote, "2026-27", seq), Kind: invoicenumber.KindCreditNote,
		Reason: "return", Credit: c, IssuedAt: fixedNow(), IssuedByMembership: memberid.ID(ids.NewV7().String()),
	})
	require.NoError(t, err)
	return n
}

// GOR-I6: a credit note credits invoice lines by taxable value; each line's heads are worked out on the
// invoice's place of supply by the same rule (IGST here: Karnataka to Maharashtra), with the line's HSN
// and rate; the note that credits the last of a line takes what is left of its heads, and the note
// that closes the invoice takes what is left of its round-off, so the notes add up to the invoice.
func TestPrice_CreditsLinesByHeadAndAddsUpToTheInvoice(t *testing.T) {
	t.Parallel()
	// 10 x 90.00 at 18% = 900.00 + IGST 162.00; 3 x 3.33 at 5% = 9.99 + IGST 0.50; 1,072.49 -> 1,072.00
	inv := issue(t, quotation.TaxBasis{CompanyState: "29", PlaceOfSupply: "27", RoundOff: true},
		item("p1", "30049099", 10, 9000, 1800), item("p2", "30039011", 3, 333, 500))
	require.Equal(t, int64(107200), inv.GrandTotalPaise())
	require.Equal(t, int64(-49), inv.Totals().RoundOffPaise)

	first, err := creditnote.Price(inv, nil, []creditnote.LineRequest{{Line: 0, TaxablePaise: 45000}}, rule)
	require.NoError(t, err)
	require.Equal(t, creditnote.Credit{
		Lines:        []creditnote.Line{{Line: 0, ProductID: "p1", HSN: "30049099", GSTRateBps: 1800, TaxablePaise: 45000, Tax: quotation.Tax{IGST: 8100}}},
		TaxablePaise: 45000, Tax: quotation.Tax{IGST: 8100}, AmountPaise: 53100,
	}, first, "half of line 0: IGST on the invoice's place of supply, no round-off")
	existing := []*creditnote.CreditNote{note(t, inv, first, 1)}

	rest, err := creditnote.Remainder(inv, existing, rule)
	require.NoError(t, err)
	require.Equal(t, []creditnote.LineRequest{{Line: 0, TaxablePaise: 45000}, {Line: 1, TaxablePaise: 999}}, rest)

	last, err := creditnote.Price(inv, existing, rest, rule)
	require.NoError(t, err)
	require.Equal(t, quotation.Tax{IGST: 8100 + 50}, last.Tax)
	require.Equal(t, int64(-49), last.RoundOffPaise, "the note that closes the invoice takes its round-off")
	require.Equal(t, inv.GrandTotalPaise(), first.AmountPaise+last.AmountPaise, "the notes add up to the invoice")
	existing = append(existing, note(t, inv, last, 2))

	rest, err = creditnote.Remainder(inv, existing, rule)
	require.NoError(t, err)
	require.Empty(t, rest, "fully credited")
	_, err = creditnote.Price(inv, existing, []creditnote.LineRequest{{Line: 1, TaxablePaise: 1}}, rule)
	require.ErrorIs(t, err, creditnote.ErrExceedsInvoice)
}

// Within the state each head is rounded on its own; partial credits that each round up cannot take a
// head past what the invoice line holds (refused), and the last of the line takes exactly what is left.
func TestPrice_AHeadNeverGoesPastTheLine(t *testing.T) {
	t.Parallel()
	// 1 x 1.00 at 5% within Karnataka: CGST 2.5 -> 3, SGST 3
	inv := issue(t, quotation.TaxBasis{CompanyState: "29", PlaceOfSupply: "29"}, item("p", "30049099", 1, 100, 500))
	var existing []*creditnote.CreditNote
	for i := range 3 { // 0.20 each: 0.5 -> 1 per head
		c, err := creditnote.Price(inv, existing, []creditnote.LineRequest{{Line: 0, TaxablePaise: 20}}, rule)
		require.NoError(t, err)
		require.Equal(t, quotation.Tax{CGST: 1, SGST: 1}, c.Tax)
		existing = append(existing, note(t, inv, c, int64(i+1)))
	}
	_, err := creditnote.Price(inv, existing, []creditnote.LineRequest{{Line: 0, TaxablePaise: 20}}, rule)
	require.ErrorIs(t, err, creditnote.ErrExceedsInvoice, "a fourth 0.20 would take CGST past the line's 3")
	le, ok := creditnote.IsLineError(err)
	require.True(t, ok)
	require.Equal(t, 0, le.Index)

	c, err := creditnote.Price(inv, existing, []creditnote.LineRequest{{Line: 0, TaxablePaise: 40}}, rule)
	require.NoError(t, err, "the rest of the line takes what is left of each head")
	require.Equal(t, quotation.Tax{}, c.Tax)
}

func TestPrice_RefusesABadRequest(t *testing.T) {
	t.Parallel()
	inv := issue(t, quotation.TaxBasis{CompanyState: "29", PlaceOfSupply: "29"}, item("p1", "30049099", 2, 1000, 1800), item("p2", "30049099", 1, 500, 500))
	for name, tc := range map[string]struct {
		asks  []creditnote.LineRequest
		want  error
		index int
	}{
		"over the line":     {[]creditnote.LineRequest{{Line: 1, TaxablePaise: 501}}, creditnote.ErrExceedsInvoice, 0},
		"a line twice":      {[]creditnote.LineRequest{{Line: 0, TaxablePaise: 1}, {Line: 0, TaxablePaise: 1}}, creditnote.ErrInvalid, 1},
		"no such line":      {[]creditnote.LineRequest{{Line: 0, TaxablePaise: 1}, {Line: 2, TaxablePaise: 1}}, creditnote.ErrInvalid, 1},
		"a negative line":   {[]creditnote.LineRequest{{Line: -1, TaxablePaise: 1}}, creditnote.ErrInvalid, 0},
		"nothing credited":  {[]creditnote.LineRequest{{Line: 0, TaxablePaise: 0}}, creditnote.ErrInvalid, 0},
		"a negative credit": {[]creditnote.LineRequest{{Line: 0, TaxablePaise: -5}}, creditnote.ErrInvalid, 0},
	} {
		_, err := creditnote.Price(inv, nil, tc.asks, rule)
		require.ErrorIs(t, err, tc.want, name)
		le, ok := creditnote.IsLineError(err)
		require.True(t, ok, name)
		require.Equal(t, tc.index, le.Index, name)
	}
	_, err := creditnote.Price(inv, nil, nil, rule)
	require.ErrorIs(t, err, creditnote.ErrInvalid, "no lines")
	_, err = creditnote.Price(inv, nil, []creditnote.LineRequest{{Line: 0, TaxablePaise: 1}}, nil)
	require.ErrorIs(t, err, quotation.ErrNoTaxRule)
}

// F2 (Task 10, controller decision 5): a cancellation note credits what the invoice still stands for less what was
// written off (billed − credited − written off), to the paisa, so the money a cancel frees is what the person was asked
// about; a written-off part is never freed. With nothing written off it is the whole remainder (the round-off
// included); a part is spread over the lines by value, each line's heads by the rule, the last paise as the note's
// round-off; nothing left once the write-off covers it.
func TestCancellationCredit_CreditsWhatIsLeftLessTheWriteOff(t *testing.T) {
	t.Parallel()
	// 10 x 90.00 at 18% = 900.00 + IGST 162.00; 3 x 3.33 at 5% = 9.99 + IGST 0.50; 1,072.49 -> 1,072.00
	inter := issue(t, quotation.TaxBasis{CompanyState: "29", PlaceOfSupply: "27", RoundOff: true},
		item("p1", "30049099", 10, 9000, 1800), item("p2", "30039011", 3, 333, 500))
	// within the state (CGST + SGST, each rounded): 7 x 13.37 at 18%, 1 x 250.00 at 5%, no round-off
	within := issue(t, quotation.TaxBasis{CompanyState: "29", PlaceOfSupply: "29"},
		item("p3", "30049099", 7, 1337, 1800), item("p4", "30039011", 1, 25000, 500))

	whole, err := creditnote.CancellationCredit(inter, nil, 0, rule)
	require.NoError(t, err)
	rest, err := creditnote.Remainder(inter, nil, rule)
	require.NoError(t, err)
	want, err := creditnote.Price(inter, nil, rest, rule)
	require.NoError(t, err)
	for i, it := range inter.LineItems() {
		want.Lines[i].Units, want.Lines[i].BilledUnits = it.Units(), int64(it.Quantity)
	}
	require.Equal(t, want, whole, "nothing written off: the whole remainder")

	for _, tc := range []struct {
		name       string
		inv        *invoice.Invoice
		existing   func(*invoice.Invoice) []*creditnote.CreditNote
		writtenOff int64
	}{
		{"a write-off of 100.00", inter, nil, 10_000},
		{"a write-off of one paisa", inter, nil, 1},
		{"a write-off inside the round-off", inter, nil, 30},
		{"most of it written off", inter, nil, 107_199},
		{"within the state", within, nil, 7_77},
		{"after an earlier credit note", inter, func(inv *invoice.Invoice) []*creditnote.CreditNote {
			c, err := creditnote.Price(inv, nil, []creditnote.LineRequest{{Line: 0, TaxablePaise: 45000}}, rule)
			require.NoError(t, err)
			return []*creditnote.CreditNote{note(t, inv, c, 1)}
		}, 2_345},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var existing []*creditnote.CreditNote
			if tc.existing != nil {
				existing = tc.existing(tc.inv)
			}
			left := creditnote.RemainingPaise(tc.inv.GrandTotalPaise(), existing)
			got, err := creditnote.CancellationCredit(tc.inv, existing, tc.writtenOff, rule)
			require.NoError(t, err)
			require.Equal(t, left-tc.writtenOff, got.AmountPaise, "billed − credited − written off, to the paisa")
			n, err := creditnote.New(creditnote.NewInput{ID: creditnote.ID(ids.NewV7().String()), TenantID: tc.inv.TenantID(), InvoiceID: tc.inv.ID(),
				Number: invoicenumbertest.Number(invoicenumber.KindCancellationNote, "2026-27", 1), Kind: invoicenumber.KindCancellationNote,
				Reason: "order cancelled", Credit: got, IssuedAt: fixedNow(), IssuedByMembership: memberid.ID(ids.NewV7().String())})
			require.NoError(t, err, "a note the aggregate takes: heads within the lines, a round-off of a rupee at most")
			for _, l := range got.Lines {
				if l.TaxablePaise == 0 {
					require.Positive(t, l.Units, "a line without money is there for its units")
					continue
				}
				left, err := creditnote.Price(tc.inv, existing, []creditnote.LineRequest{{Line: l.Line, TaxablePaise: l.TaxablePaise}}, rule)
				require.NoError(t, err, "each line within what it still stands for")
				require.Equal(t, left.Lines[0].Tax, l.Tax, "each line's heads by the rule")
			}
			require.NoError(t, creditnote.CheckWithinInvoice(tc.inv.GrandTotalPaise(), append(existing, n), 0))
		})
	}

	none, err := creditnote.CancellationCredit(inter, nil, inter.GrandTotalPaise(), rule)
	require.NoError(t, err)
	require.Zero(t, none.AmountPaise, "all of it written off: nothing to credit")
	require.Len(t, none.Lines, 2, "the goods still come back")
	for _, l := range none.Lines {
		require.Zero(t, l.TaxablePaise)
		require.Positive(t, l.Units)
	}
	_, err = creditnote.CancellationCredit(inter, nil, -1, rule)
	require.ErrorIs(t, err, creditnote.ErrInvalid)
}
