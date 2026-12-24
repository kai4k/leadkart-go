package invoice_test

import (
	"github.com/stretchr/testify/require"

	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/common/ids"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber/invoicenumbertest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

func fixedNow() time.Time { return time.Date(2026, 5, 26, 12, 0, 0, 0, time.UTC) }

func sampleItem() quotation.LineItem {
	return quotation.LineItem{
		ProductID:     ids.NewV7().String(),
		SKU:           "AMOX-500-T10",
		Description:   "Amoxicillin 500mg Tablet",
		Quantity:      100,
		UnitMrpPaise:  9500,
		UnitSalePaise: 6500,
		GstRateBps:    500,
		HSN:           "30049099",
	}
}

func sampleNumber() invoicenumber.Number {
	return invoicenumbertest.Number(invoicenumber.KindInvoice, "2026-27", 47)
}

func sampleNewInput(t *testing.T) invoice.NewInput {
	t.Helper()
	return invoice.NewInput{
		Seller:    invoice.Seller{GSTIN: "29ABCDE1234F1Z5"},
		ID:        invoice.ID(ids.NewV7().String()),
		TenantID:  tenancy.ID(ids.NewV7().String()),
		OrderID:   order.ID(ids.NewV7().String()),
		Number:    sampleNumber(),
		LineItems: []quotation.LineItem{sampleItem()},
		TaxBasis:  quotation.TaxBasis{CompanyState: "29", PlaceOfSupply: "29"},
		Totals:    quotation.Totals{SubtotalPaise: 650000, Tax: quotation.Tax{CGST: 16250, SGST: 16250}, GrandTotalPaise: 682500},
		TaxRule:   gsttax.Sales{},
		IssuedAt:  fixedNow(),
		Issuer:    invoice.Issuer{MembershipID: memberid.ID(ids.NewV7().String())},
		TermsDays: 30,
		DueOn:     time.Date(2026, 6, 25, 0, 0, 0, 0, time.UTC),
		Buyer:     invoice.Buyer{LeadID: ids.NewV7().String(), Name: "City Medicos", GSTIN: "29ABCDE1234F1Z5"},
	}
}

func TestInvoice_New_HappyPath(t *testing.T) {
	t.Parallel()
	in := sampleNewInput(t)
	inv, err := invoice.New(in)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if inv.Number().String() != "INV/26-27/00047" {
		t.Errorf("Number=%s", inv.Number())
	}
	if inv.GrandTotalPaise() != 682500 {
		t.Errorf("GrandTotalPaise=%d", inv.GrandTotalPaise())
	}
	if got := len(inv.LineItems()); got != 1 {
		t.Errorf("LineItems len=%d want 1", got)
	}
}

func TestInvoice_New_RejectsInvalid(t *testing.T) {
	t.Parallel()
	base := sampleNewInput(t)

	cases := []struct {
		name string
		mod  func(*invoice.NewInput)
	}{
		{"zero id", func(in *invoice.NewInput) { in.ID = "" }},
		{"zero tenant", func(in *invoice.NewInput) { in.TenantID = "" }},
		{"zero order", func(in *invoice.NewInput) { in.OrderID = "" }},
		{"zero number", func(in *invoice.NewInput) { in.Number = invoicenumber.Number{} }},
		{"wrong number kind", func(in *invoice.NewInput) {
			in.Number = invoicenumbertest.Number(invoicenumber.KindCreditNote, "2026-27", 1)
		}},
		{"empty items", func(in *invoice.NewInput) { in.LineItems = nil }},
		{"grand != subtotal+tax", func(in *invoice.NewInput) { in.Totals.GrandTotalPaise = 999999 }},
		{"negative subtotal", func(in *invoice.NewInput) {
			in.Totals.SubtotalPaise = -1
			in.Totals.GrandTotalPaise = -1 + in.Totals.TaxPaise()
		}},
		// PUR-I26: the heads follow the place of supply, the round-off stays within half a rupee
		{"IGST within the state", func(in *invoice.NewInput) {
			in.Totals.Tax = quotation.Tax{IGST: 32500}
		}},
		{"totals the lines do not come to", func(in *invoice.NewInput) {
			in.Totals.Tax, in.Totals.GrandTotalPaise = quotation.Tax{CGST: 16251, SGST: 16250}, 682501
		}},
		// GSTR-1 needs an HSN on every taxable sale: no line without one is invoiced (pricing refuses such a
		// product first), so the summary never has an empty-HSN row
		{"a line without an HSN", func(in *invoice.NewInput) {
			li := sampleItem()
			li.HSN = " "
			in.LineItems = []quotation.LineItem{li}
		}},
		{"no tax rule", func(in *invoice.NewInput) { in.TaxRule = nil }},
		{"CGST between states", func(in *invoice.NewInput) { in.TaxBasis.PlaceOfSupply = "27" }},
		{"round-off over half a rupee", func(in *invoice.NewInput) {
			in.Totals.RoundOffPaise, in.Totals.GrandTotalPaise = 51, 682551
		}},
		{"grand without the round-off", func(in *invoice.NewInput) { in.Totals.RoundOffPaise = 20 }},
		{"bad place of supply", func(in *invoice.NewInput) { in.TaxBasis.PlaceOfSupply = "K" }},
		{"zero issued at", func(in *invoice.NewInput) { in.IssuedAt = time.Time{} }},
		{"zero issuer", func(in *invoice.NewInput) { in.Issuer = invoice.Issuer{} }},
		{"both issuers", func(in *invoice.NewInput) { in.Issuer.OperatorPersonID = ids.NewV7().String() }},
		{"negative terms", func(in *invoice.NewInput) { in.TermsDays = -1 }},
		{"terms over a year", func(in *invoice.NewInput) { in.TermsDays = 366 }},
		{"no due date", func(in *invoice.NewInput) { in.DueOn = time.Time{} }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			in := base
			c.mod(&in)
			if _, err := invoice.New(in); !errors.Is(err, invoice.ErrInvalid) {
				t.Errorf("want ErrInvalid, got %v", err)
			}
		})
	}
}

func TestInvoice_UnmarshalFromDB_Roundtrip(t *testing.T) {
	t.Parallel()
	original, _ := invoice.New(sampleNewInput(t))
	snap := invoice.Snapshot{
		ID:        original.ID(),
		TenantID:  original.TenantID(),
		OrderID:   original.OrderID(),
		Buyer:     original.Buyer(),
		Number:    original.Number(),
		LineItems: original.LineItems(),
		TaxLines:  original.TaxLines(),
		TaxBasis:  original.TaxBasis(),
		Totals:    original.Totals(),
		IssuedAt:  original.IssuedAt(),
		Issuer:    original.Issuer(),
		TermsDays: original.TermsDays(),
		DueOn:     original.DueOn(),
	}
	hydrated := invoice.UnmarshalFromDB(snap)
	if hydrated.TermsDays() != 30 || !hydrated.DueOn().Equal(original.DueOn()) {
		t.Errorf("terms / due date lost on the roundtrip: %d %v", hydrated.TermsDays(), hydrated.DueOn())
	}
	if hydrated.Number().String() != original.Number().String() {
		t.Errorf("number mismatch after roundtrip")
	}
	if len(hydrated.LineItems()) != len(original.LineItems()) {
		t.Errorf("line items count mismatch")
	}
	if hydrated.Totals() != original.Totals() || hydrated.TaxBasis() != original.TaxBasis() || hydrated.Buyer() != original.Buyer() {
		t.Errorf("totals or place of supply lost on the roundtrip")
	}
}

// PUR-I26: a rounded invoice owes subtotal + heads + round-off.
func TestInvoice_New_RoundOffInTheGrandTotal(t *testing.T) {
	t.Parallel()
	in := sampleNewInput(t)
	// 35.30 at 5% between states: IGST 1.77 (1.765 up), 37.07 rounded to 37 (-0.07)
	in.LineItems = []quotation.LineItem{{ProductID: ids.NewV7().String(), SKU: "S", Quantity: 1, UnitSalePaise: 3530, GstRateBps: 500, HSN: "3004"}}
	in.TaxBasis = quotation.TaxBasis{CompanyState: "29", PlaceOfSupply: "27", RoundOff: true}
	in.Totals = quotation.Totals{SubtotalPaise: 3530, Tax: quotation.Tax{IGST: 177}, RoundOffPaise: -7, GrandTotalPaise: 3700}
	inv, err := invoice.New(in)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if inv.GrandTotalPaise() != 3700 || inv.TaxPaise() != 177 || inv.TaxBasis().PlaceOfSupply != "27" {
		t.Errorf("got grand %d tax %d basis %+v", inv.GrandTotalPaise(), inv.TaxPaise(), inv.TaxBasis())
	}
}

// The e-way value counts taxed goods with their tax; exempt goods and the round-off stay out.
func TestInvoice_EwayValueExcludesUntaxedLinesAndRoundOff(t *testing.T) {
	t.Parallel()
	in := sampleNewInput(t)
	in.LineItems = []quotation.LineItem{
		{ProductID: ids.NewV7().String(), SKU: "A", Quantity: 1, UnitSalePaise: 4035, GstRateBps: 500, HSN: "3004"},
		{ProductID: ids.NewV7().String(), SKU: "B", Quantity: 1, UnitSalePaise: 1000, HSN: "3002"},
	}
	in.TaxBasis = quotation.TaxBasis{CompanyState: "29", PlaceOfSupply: "29", RoundOff: true}
	totals, err := quotation.ComputeTotals(in.LineItems, in.TaxBasis, gsttax.Sales{})
	require.NoError(t, err)
	in.Totals = totals
	inv, err := invoice.New(in)
	require.NoError(t, err)
	require.NotZero(t, totals.RoundOffPaise)
	require.Equal(t, int64(4237), inv.EwayValuePaise())
}

// The per-HSN summary of a B2B GST invoice (GSTR-1): one row per (HSN, rate), each head the sum of the
// lines' own heads (each line rounded per head), so the rows add up to the invoice's taxable value and
// tax exactly; lines of one HSN at two rates are two rows.
func TestInvoice_New_BuildsThePerHSNSummary(t *testing.T) {
	t.Parallel()
	in := sampleNewInput(t)
	in.LineItems = []quotation.LineItem{
		// 35.30 at 5%: 0.88 + 0.88 a line; two such lines are 1.76 + 1.76 (never 1.77 + 1.77 of 70.60)
		{ProductID: ids.NewV7().String(), SKU: "A", Quantity: 1, UnitSalePaise: 3530, GstRateBps: 500, HSN: "30049099"},
		{ProductID: ids.NewV7().String(), SKU: "B", Quantity: 1, UnitSalePaise: 3530, GstRateBps: 500, HSN: "30049099"},
		{ProductID: ids.NewV7().String(), SKU: "C", Quantity: 2, UnitSalePaise: 10000, GstRateBps: 1800, HSN: "30049099"},
		{ProductID: ids.NewV7().String(), SKU: "D", Quantity: 1, UnitSalePaise: 5000, GstRateBps: 1800, HSN: "4819"},
	}
	totals, err := quotation.ComputeTotals(in.LineItems, in.TaxBasis, gsttax.Sales{})
	if err != nil {
		t.Fatal(err)
	}
	in.Totals = totals
	inv, err := invoice.New(in)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	want := []invoice.TaxLine{
		{HSNCode: "30049099", UQC: invoice.UQCPacks, Quantity: 2, GSTRateBps: 500, TaxableValuePaise: 7060, CGSTPaise: 176, SGSTPaise: 176, TaxAmountPaise: 352},
		{HSNCode: "30049099", UQC: invoice.UQCPacks, Quantity: 2, GSTRateBps: 1800, TaxableValuePaise: 20000, CGSTPaise: 1800, SGSTPaise: 1800, TaxAmountPaise: 3600},
		{HSNCode: "4819", UQC: invoice.UQCPacks, Quantity: 1, GSTRateBps: 1800, TaxableValuePaise: 5000, CGSTPaise: 450, SGSTPaise: 450, TaxAmountPaise: 900},
	}
	got := inv.TaxLines()
	if len(got) != len(want) {
		t.Fatalf("tax lines %+v", got)
	}
	var taxable, tax int64
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("row %d = %+v, want %+v", i, got[i], want[i])
		}
		taxable += got[i].TaxableValuePaise
		tax += got[i].TaxAmountPaise
	}
	if taxable != inv.SubtotalPaise() || tax != inv.TaxPaise() {
		t.Errorf("the rows add up to %d + %d, the invoice is %d + %d", taxable, tax, inv.SubtotalPaise(), inv.TaxPaise())
	}
}

// Apply credit plan 2 T3 (F9): an operator issuing an invoice inside the company's operator scope is its issuer, with no
// membership; the pair round-trips through the snapshot.
func TestNew_AnOperatorIssuesWithoutAMembership(t *testing.T) {
	t.Parallel()
	in := sampleNewInput(t)
	in.Issuer = invoice.Issuer{OperatorPersonID: ids.NewV7().String()}
	inv, err := invoice.New(in)
	if err != nil {
		t.Fatalf("an operator's invoice: %v", err)
	}
	if got := inv.Issuer(); got != in.Issuer {
		t.Fatalf("issuer %+v, want %+v", got, in.Issuer)
	}
}

// The buyer is frozen on the document at issue: the list filters and prints it without asking CRM.
func TestInvoice_BuyerIsFrozenAtIssue(t *testing.T) {
	t.Parallel()
	in := sampleNewInput(t)
	inv, err := invoice.New(in)
	require.NoError(t, err)
	require.Equal(t, in.Buyer, inv.Buyer())

	for name, mod := range map[string]func(*invoice.Buyer){
		"no customer": func(b *invoice.Buyer) { b.LeadID = "" },
		"no name":     func(b *invoice.Buyer) { b.Name = "" },
	} {
		bad := sampleNewInput(t)
		mod(&bad.Buyer)
		_, err := invoice.New(bad)
		require.ErrorIs(t, err, invoice.ErrInvalid, name)
	}
}

// The frozen blocks survive rehydration, and a seller with no GSTIN is refused.
func TestInvoice_NewKeepsTheParties(t *testing.T) {
	t.Parallel()
	in := sampleNewInput(t)
	in.Seller.LegalName = "Seller Pharma"
	in.Payment = invoice.Payment{UPIID: "pay@upi", Bank: &invoice.Bank{IFSC: "HDFC0000001"}}
	in.Terms = invoice.Terms{Jurisdiction: "Bengaluru"}
	inv, err := invoice.New(in)
	require.NoError(t, err)
	back := invoice.UnmarshalFromDB(invoice.Snapshot{Buyer: inv.Buyer(), Seller: inv.Seller(), Payment: inv.Payment(), Terms: inv.Terms()})
	require.Equal(t, in.Seller, back.Seller())
	require.Equal(t, in.Payment, back.Payment())
	require.Equal(t, in.Terms, back.Terms())

	in.Seller.GSTIN = ""
	_, err = invoice.New(in)
	require.ErrorIs(t, err, invoice.ErrInvalid)
}
