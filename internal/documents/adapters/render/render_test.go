package render

import (
	"bytes"
	"flag"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/reportperiod"
	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/app/query"
	"github.com/leadkart/leadkart-go/internal/documents/app/sources"
	"github.com/leadkart/leadkart-go/internal/documents/domain/kind"
)

var update = flag.Bool("update", false, "rewrite the golden files")

type sample struct {
	printdoc.Sheet

	Parties []printdoc.Party
	Lines   []printdoc.Line
	Tax     []printdoc.TaxRow
	Totals  printdoc.Totals
	Terms   printdoc.Terms
}

func sampleData() sample {
	return sample{
		Sheet: printdoc.Sheet{
			Meta: printdoc.Meta{Title: "Tax Invoice", Number: "INV/26-27/1"},
			Letterhead: printdoc.Letterhead{
				LegalName: "Acme Pharma Private Limited", DisplayName: "Acme Pharma",
				AddressLines: []string{"12 Industrial Area", "Baddi 173205"}, StateCode: "02", StateName: "Himachal Pradesh",
				GSTIN: "02AAACA1234A1Z5", PAN: "AAACA1234A", Phone: "9800000000", Email: "accounts@acme.example",
				Licences: []printdoc.Licence{{Forms: []string{"20B", "21B"}, Number: "HP-123", ValidTo: "2029-03-31"}},
				Logo:     &printdoc.Image{PNG: []byte("logo")}, Signature: &printdoc.Image{PNG: []byte("signature")},
				SignatoryName: "R. Sharma", SignatoryTitle: "Authorised signatory",
			},
			Payment: &printdoc.Payment{BankLines: []string{"HDFC Bank, A/c 123456"}, UPIID: "acme@hdfc", UPIQR: []byte("qr")},
		},
		Parties: []printdoc.Party{
			{Title: "Bill to", Name: "City Medicos", AddressLines: []string{"Main Bazaar"}, StateCode: "02", GSTIN: "02BBBCB1234B1Z5"},
			{Title: "Ship to", Name: "City Medicos godown", ContactPerson: "Meena", Phone: "9811111111"},
		},
		Lines: []printdoc.Line{
			{No: 1, Description: "Paracetamol 500", HSN: "3004", Unit: "PAC", Quantity: 10, RatePaise: 12000, GSTRateBps: 1200, TaxablePaise: 120000, AmountPaise: 134400,
				Batches: []printdoc.Batch{{Number: "B1", ExpiryMonth: "2027-03", Quantity: 6}, {Number: "B2", ExpiryMonth: "2027-08", Quantity: 4}}},
			{No: 2, Description: "Cetirizine", HSN: "3004", Unit: "PAC", Quantity: 5, RatePaise: 4000, DiscountBps: 250, GSTRateBps: 1200, TaxablePaise: 19500, AmountPaise: 21840},
			{No: 3, Description: "Syrup", HSN: "3004", Unit: "BTL", Quantity: 2, RatePaise: 6000, GSTRateBps: 1800, TaxablePaise: 12000, AmountPaise: 14160},
		},
		Tax: []printdoc.TaxRow{
			{HSN: "3004", RateBps: 1200, TaxablePaise: 139500, CGSTPaise: 8370, SGSTPaise: 8370, TaxPaise: 16740},
			{HSN: "3004", RateBps: 1800, TaxablePaise: 12000, CGSTPaise: 1080, SGSTPaise: 1080, TaxPaise: 2160},
		},
		Totals: printdoc.Totals{SubtotalPaise: 151500, CGSTPaise: 9450, SGSTPaise: 9450, GrandTotalPaise: 170400},
		Terms:  printdoc.Terms{Lines: []string{"Goods once sold are not taken back."}, Declaration: "Particulars are true.", Jurisdiction: "Solan"},
	}
}

func sampleKit(t *testing.T) *Kit {
	t.Helper()
	kit, err := newKit(os.DirFS("testdata"), map[string]sheetTemplate{
		"kit-sample": {file: "kit-sample.gohtml"},
		"kit-wide":   {file: "kit-sample.gohtml", orientation: printdoc.OrientationLandscape},
	})
	require.NoError(t, err)
	return kit
}

func TestNew_ParsesTheShippedTemplates(t *testing.T) {
	t.Parallel()
	kit, err := New()
	require.NoError(t, err)
	assert.Len(t, kit.styles, 2)
}

func TestKit_EscapesEverySourceString(t *testing.T) {
	t.Parallel()
	data := sampleData()
	data.Parties[0].Name = "<script>x</script>"
	data.Letterhead.DisplayName = "<script>y</script>"

	page, err := sampleKit(t).Render("kit-sample", data, "<script>z</script>")
	require.NoError(t, err)
	for _, html := range [][]byte{page.Index, page.Header, page.Footer} {
		assert.NotContains(t, string(html), "<script")
	}
	assert.Contains(t, string(page.Index), "&lt;script&gt;x")
}

func TestKit_PartialsGolden(t *testing.T) {
	t.Parallel()
	page, err := sampleKit(t).Render("kit-sample", sampleData(), "Original for recipient")
	require.NoError(t, err)
	const golden = "testdata/golden/kit-sample.html"
	if *update {
		require.NoError(t, os.WriteFile(golden, page.Index, 0o600))
	}
	want, err := os.ReadFile(golden)
	require.NoError(t, err)
	assert.Equal(t, strings.ReplaceAll(string(want), "\r\n", "\n"), strings.ReplaceAll(string(page.Index), "\r\n", "\n"))
	assert.Contains(t, string(page.Header), "Original for recipient")
	assert.Contains(t, string(page.Footer), `class="totalPages"`)
}

func TestKit_ImagesAreLocalFiles(t *testing.T) {
	t.Parallel()
	page, err := sampleKit(t).Render("kit-sample", sampleData(), "")
	require.NoError(t, err)
	assert.Contains(t, string(page.Index), `src="logo.png"`)
	assert.Equal(t, []byte("logo"), page.Images["logo.png"])
	for _, src := range regexp.MustCompile(`(?:src|href)="([^"]*)"`).FindAllSubmatch(page.Index, -1) {
		name := string(src[1])
		if _, isStyle := page.Styles[name]; !isStyle {
			assert.Contains(t, page.Images, name)
		}
	}
}

func TestKit_LandscapeTemplateLinksTheLandscapeCSS(t *testing.T) {
	t.Parallel()
	kit := sampleKit(t)
	wide, err := kit.Render("kit-wide", sampleData(), "")
	require.NoError(t, err)
	upright, err := kit.Render("kit-sample", sampleData(), "")
	require.NoError(t, err)

	assert.Equal(t, printdoc.OrientationLandscape, wide.Orientation)
	assert.True(t, bytes.Contains(wide.Index, []byte(`href="a4-landscape.css"`)))
	assert.True(t, bytes.Contains(upright.Index, []byte(`href="a4.css"`)))
}

func TestKit_UnknownTemplate(t *testing.T) {
	t.Parallel()
	_, err := sampleKit(t).Render("nothing", sampleData(), "")
	assert.ErrorContains(t, err, `no template "nothing"`)
}

func TestKit_HasTheTemplateOfEveryRegisteredKind(t *testing.T) {
	t.Parallel()
	kit, err := New()
	require.NoError(t, err)
	var missing []kind.Slug
	for slug, e := range kind.Registered() {
		if _, ok := kit.pages[e.Template]; !ok {
			missing = append(missing, slug)
		}
	}
	assert.Empty(t, missing)
}

func purchaseSamples() map[string]printdoc.Picturer {
	sheet := func(title, number string) printdoc.Sheet {
		return printdoc.Sheet{Letterhead: sampleData().Letterhead, Meta: printdoc.Meta{Title: title, Number: number, Date: "2026-12-01"}}
	}
	supplier := printdoc.Party{Title: "To", Name: "Maker Labs", AddressLines: []string{"Peenya"}, StateCode: "29", GSTIN: "29AAACM1234A1Z5", DrugLicences: "DL KA-1"}
	cheque := query.SlipChequeFacts{Number: "000123", Date: time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC), DraweeBank: "SBI", DrawerName: "City Medicos", AmountPaise: 500000}
	return map[string]printdoc.Picturer{
		"purchase-order": &sources.PurchaseOrderData{
			Sheet: sheet("Purchase order", "PO-0001"), Supplier: supplier,
			DeliverTo:  printdoc.Party{Title: "Deliver to", Name: "Acme Pharma Private Limited", StateCode: "02"},
			ExpectedOn: "2026-12-20", Cancelled: true, Notes: "Pack in tens.",
			Lines:        []query.PurchaseOrderLineFacts{{Description: "Paracetamol", HSN: "3004", Quantity: 100, FreeQuantity: 10, RatePaise: 1000, GSTRateBps: 1200, AmountPaise: 112000}},
			TaxablePaise: 100000, TaxPaise: 12000, TotalPaise: 112000,
		},
		"debit-note": &sources.DebitNoteData{
			Sheet: sheet("Debit note", "DN-0001"), Supplier: supplier, BillNumber: "M/77", BillDate: "2026-11-02", Reason: "Damaged",
			Lines:  []query.DebitNoteLineFacts{{Description: "Paracetamol", HSN: "3004", BatchNumber: "B1", Quantity: 5, RatePaise: 1000, GSTRateBps: 1200, TaxablePaise: 5000, IGSTPaise: 600, AmountPaise: 5600}},
			Totals: printdoc.Totals{SubtotalPaise: 5000, IGSTPaise: 600, GrandTotalPaise: 5600},
		},
		"job-work-challan": &sources.JobWorkChallanData{
			Sheet: sheet("Delivery challan for job work", "JW-0001"), JobWorker: supplier, PlaceOfSupply: "Karnataka 29",
			Purpose: "Tableting", ReturnDueOn: "2027-12-01",
			Lines:      []query.JobWorkLineFacts{{Description: "Paracetamol powder", HSN: "2924", UQC: "KGS", Quantity: 25, ValuePaise: 250000, GSTRateBps: 1800}},
			TotalPaise: 250000,
		},
		"deposit-slip": &sources.DepositSlipData{
			Sheet:   sheet("Bank deposit slip", "DS-0001"),
			Account: query.BankAccountFacts{Name: "Current", Bank: "HDFC", Branch: "Baddi", IFSC: "HDFC0000001", AccountNumber: "50100012345678"},
			Cheques: []query.SlipChequeFacts{cheque}, TotalPaise: 500000,
		},
	}
}

func TestTemplates_PurchaseGolden(t *testing.T) {
	t.Parallel()
	kit, err := New()
	require.NoError(t, err)
	mustSay := map[string][]string{
		"purchase-order":   {"Cancelled", "Please quote PO-0001 on your delivery challan and your invoice.", "20 Dec 2026"},
		"debit-note":       {"Against bill: M/77 dated 2 Nov 2026", "B1"},
		"job-work-challan": {"Goods sent for job work under section 143 of the CGST Act; to be returned by 1 Dec 2027.", "Place of supply: Karnataka 29", "KGS"},
		"deposit-slip":     {"50100012345678", "Depositor's signature", "30 Nov 2026"},
	}
	for name, data := range purchaseSamples() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			page, err := kit.Render(name, data, "Original for consignee")
			require.NoError(t, err)
			got := strings.ReplaceAll(string(page.Index), "\r\n", "\n")
			golden := "testdata/golden/" + name + ".html"
			if *update {
				require.NoError(t, os.WriteFile(golden, []byte(got), 0o600))
			}
			want, err := os.ReadFile(golden)
			require.NoError(t, err)
			assert.Equal(t, strings.ReplaceAll(string(want), "\r\n", "\n"), got)
			for _, line := range mustSay[name] {
				assert.Contains(t, got, line)
			}
		})
	}
}

func salesSamples() map[string]printdoc.Picturer {
	sheet := func(title, number string) printdoc.Sheet {
		return printdoc.Sheet{Letterhead: sampleData().Letterhead, Meta: printdoc.Meta{Title: title, Number: number, Date: "2026-12-01"}}
	}
	buyer := printdoc.Party{Title: "Bill to", Name: "City Medicos", AddressLines: []string{"Mall Road"}, StateCode: "02", GSTIN: "02AAACM1234A1Z5", DrugLicences: "HP-20B-1"}
	line := printdoc.Line{
		No: 1, Description: "Paracetamol", HSN: "3004", Unit: "PAC", Quantity: 10, UnitMRPPaise: 2000, RatePaise: 1000, GSTRateBps: 1200,
		TaxablePaise: 10000, CGSTPaise: 600, SGSTPaise: 600, AmountPaise: 11200,
		Batches: []printdoc.Batch{{Number: "B1", ExpiryMonth: "2028-05", ManufacturedOn: "2026-06-01", MRPPaise: 2000, Quantity: 10}},
	}
	invoiceSheet := sheet("Tax invoice", "INV/26-27/0001")
	invoiceSheet.Payment = &printdoc.Payment{BankLines: []string{"Account number: 501000"}, UPIID: "acme@hdfc"}
	totals := printdoc.Totals{SubtotalPaise: 10000, CGSTPaise: 600, SGSTPaise: 600, GrandTotalPaise: 11200}
	return map[string]printdoc.Picturer{
		"invoice": &sources.InvoiceData{
			Sheet: invoiceSheet, BillTo: buyer, ShipTo: buyer, DueOn: "2026-12-31", TermsDays: 30,
			PlaceOfSupply: "02", PlaceName: "Himachal Pradesh", Lines: []printdoc.Line{line},
			TaxRows: []printdoc.TaxRow{{HSN: "3004", RateBps: 1200, TaxablePaise: 10000, CGSTPaise: 600, SGSTPaise: 600, TaxPaise: 1200}},
			Totals:  totals, Terms: printdoc.Terms{Declaration: "True and correct.", Jurisdiction: "Solan"},
		},
		"credit-note": &sources.CreditNoteData{
			Sheet: sheet("Cancellation note", "CN-0001"), BillTo: buyer, InvoiceNumber: "INV/26-27/0001", InvoiceDate: "2026-11-02",
			Reason: "Order cancelled", Totals: totals,
			Lines: []query.CreditLineFacts{{No: 1, Description: "Paracetamol", HSN: "3004", GSTRateBps: 1200, TaxablePaise: 10000, CGSTPaise: 600, SGSTPaise: 600}},
		},
		"receipt": &sources.ReceiptData{
			Sheet: sheet("Receipt", "RCT-0001"), Customer: buyer, Cancelled: true, AmountPaise: 15000, Method: "upi", Reference: "UTR9",
			Applications: []query.ApplicationFacts{{Number: "INV/26-27/0001", AmountPaise: 11200}}, OnAccountPaise: 3800,
		},
		"customer-statement": sources.NewCustomerStatementData(sheet("Statement of account", "SOA-20261201"), query.StatementFacts{
			From: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC), To: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
			Customer: query.PartyFacts{Name: "City Medicos"}, OpeningPaise: -500, TotalDebitPaise: 11200, TotalCreditPaise: 5000, ClosingPaise: 5700,
			Entries: []query.StatementEntryFacts{
				{Date: time.Date(2026, 5, 2, 0, 0, 0, 0, time.UTC), Number: "INV/26-27/0001", Narration: "Invoice", DebitPaise: 11200, BalancePaise: 10700},
				{Date: time.Date(2026, 5, 3, 0, 0, 0, 0, time.UTC), Number: "RCT-0001", Narration: "Payment received", CreditPaise: 5000, BalancePaise: 5700},
				{Date: time.Date(2026, 5, 4, 0, 0, 0, 0, time.UTC), Number: "RCT-0001", Narration: "Credit applied to INV/26-27/0001", AppliedPaise: 5000, BalancePaise: 5700},
			},
			OpenBills: []query.StatementBillFacts{{Number: "INV/26-27/0001", Date: time.Date(2026, 5, 2, 0, 0, 0, 0, time.UTC), DueOn: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC), AmountPaise: 11200, OutstandingPaise: 6200, DaysOverdue: 183}},
		}),
		"packing-slip": &sources.PackingSlipData{
			Sheet: sheet("Packing slip", "SO-1"), ShipTo: buyer, OrderNumber: "SO-1", InvoiceNumber: "INV/26-27/0001",
			Lines: []printdoc.Line{line}, Boxes: 2, WeightGrams: 1500, Carrier: "BlueDart", Docket: "D123", DispatchedOn: "2026-12-02",
		},
	}
}

func TestTemplates_SalesGolden(t *testing.T) {
	t.Parallel()
	kit, err := New()
	require.NoError(t, err)
	mustSay := map[string][]string{
		"invoice":            {"Place of supply: Himachal Pradesh (02)", "Due date: 31 Dec 2026", "Mfg 1 Jun 2026", "B1", "acme@hdfc", "Solan"},
		"credit-note":        {"Cancellation note", "Against invoice INV/26-27/0001 dated 2 Nov 2026", "Reason: Order cancelled"},
		"receipt":            {"Cancelled", "UTR9", "INV/26-27/0001", "Kept on account"},
		"customer-statement": {"Period: 1 Apr 2026 to 1 Dec 2026", "Credit applied to INV/26-27/0001 (", "Closing balance", "Unpaid bills", " Cr", " Dr"},
		"packing-slip":       {"Docket number: D123", "Boxes: 2", "B1 (10)", "Dispatch date: 2 Dec 2026"},
	}
	for name, data := range salesSamples() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			page, err := kit.Render(name, data, "Original")
			require.NoError(t, err)
			got := strings.ReplaceAll(string(page.Index), "\r\n", "\n")
			golden := "testdata/golden/" + name + ".html"
			if *update {
				require.NoError(t, os.WriteFile(golden, []byte(got), 0o600))
			}
			want, err := os.ReadFile(golden)
			require.NoError(t, err)
			assert.Equal(t, strings.ReplaceAll(string(want), "\r\n", "\n"), got)
			for _, line := range mustSay[name] {
				assert.Contains(t, got, line)
			}
		})
	}
}

func TestTemplates_ReportTable(t *testing.T) {
	t.Parallel()
	kit, err := New()
	require.NoError(t, err)
	page, err := kit.Render("report", query.NewReportData(reportperiod.Printout{
		Title:   "Sales register",
		From:    time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC),
		To:      time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC),
		Columns: []reportperiod.PrintColumn{{Label: "Customer"}, {Label: "Value", Number: true}},
		Rows:    [][]string{{"<Asha>", "5.20"}},
		Totals:  []string{"Total", "5.20"},
	}), "")
	require.NoError(t, err)
	assert.Contains(t, string(page.Index), "&lt;Asha&gt;")
}
