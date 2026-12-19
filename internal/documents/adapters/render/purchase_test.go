package render

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
	"github.com/leadkart/leadkart-go/internal/documents/app/query"
	"github.com/leadkart/leadkart-go/internal/documents/app/sources"
)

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
