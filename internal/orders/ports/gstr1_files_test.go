package ports_test

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	ordersports "github.com/leadkart/leadkart-go/internal/orders/ports"
)

// The goldens pin the layout of the offline tool as third parties document it; GSTN publishes no schema,
// so importing each file into the tool stays a release check.
var update = flag.Bool("update", false, "rewrite the golden files")

// gstr1Return is a month with a row in every section, one invoice at two rates.
func gstr1Return() query.Gstr1View {
	day := time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC)
	intra := query.Gstr1Tax{TaxablePaise: 100000, CGSTPaise: 6000, SGSTPaise: 6000}
	inter := query.Gstr1Tax{TaxablePaise: 30000000, IGSTPaise: 5400000}
	b2b := query.B2BRow{GSTIN: "27AAPFU0939F1ZV", Name: "Acme Chemists", InvoiceID: "i1", Number: "INV-1", PlaceOfSupply: "27", Day: day, InvoiceValuePaise: 217001, RateBps: 1200, Gstr1Tax: intra}
	second := b2b
	second.RateBps = 500
	note := query.UnregisteredNoteRow{NoteID: "n2", Number: "CN-2", OriginalNumber: "INV-3", PlaceOfSupply: "29", Day: day, InvoiceDay: day, NoteValuePaise: 1180000, RateBps: 1800, Gstr1Tax: query.Gstr1Tax{TaxablePaise: 1000000, IGSTPaise: 180000}}
	hsn := query.HSNRow{HSN: "3004", UQC: "NOS", RateBps: 1200, Quantity: 10, ValuePaise: 112000, Gstr1Tax: intra}
	return query.Gstr1View{GSTIN: "27AAACL1234C1Z1", FP: "112026", Return: query.Gstr1{
		B2B:    []query.B2BRow{b2b, second},
		B2CL:   []query.B2CLRow{{InvoiceID: "i3", Number: "INV-3", PlaceOfSupply: "29", Day: day, InvoiceValuePaise: 35400000, RateBps: 1800, Gstr1Tax: inter}},
		B2CS:   []query.B2CSRow{{PlaceOfSupply: "27", RateBps: 1200, Gstr1Tax: intra}, {PlaceOfSupply: "29", InterState: true, RateBps: 500, Gstr1Tax: query.Gstr1Tax{TaxablePaise: -500, IGSTPaise: -25}}},
		CDNR:   []query.CreditNoteRow{{GSTIN: "27AAPFU0939F1ZV", Name: "Acme Chemists", NoteID: "n1", Number: "CN-1", OriginalNumber: "INV-1", PlaceOfSupply: "27", Day: day, InvoiceDay: day, NoteValuePaise: 112000, RateBps: 1200, Gstr1Tax: intra}},
		CDNUR:  []query.UnregisteredNoteRow{note},
		Nil:    []query.NilRow{{Registered: true, NilPaise: 5000}, {InterState: true, NilPaise: 1}},
		HSNB2B: []query.HSNRow{hsn},
		HSNB2C: []query.HSNRow{{HSN: "=2+2", UQC: "NOS", RateBps: 500, Quantity: 1, ValuePaise: 105, Gstr1Tax: query.Gstr1Tax{TaxablePaise: 100, IGSTPaise: 5}}},
		Docs: []query.DocRow{
			{Nature: "Invoices for outward supply", From: "INV-1", To: "INV-3", Total: 3, Cancelled: 1, Net: 2},
			{Nature: "Credit Note", From: "CN-1", To: "CN-2", Total: 2, Net: 2},
		},
	}}
}

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", "gstr1", name)
	if *update {
		require.NoError(t, os.WriteFile(path, got, 0o600))
	}
	want, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, string(want), string(got), name)
}

func TestGstr1JSON_MatchesTheGolden(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer

	_, err := ordersports.WriteGstr1JSON(&out, gstr1Return())

	require.NoError(t, err)
	golden(t, "return.json", out.Bytes())
}

func TestGstr1CSV_EachSectionMatchesItsGolden(t *testing.T) {
	t.Parallel()
	for section, file := range map[query.Gstr1Section]string{
		query.SectionB2B: "b2b.csv", query.SectionB2CL: "b2cl.csv", query.SectionB2CS: "b2cs.csv",
		query.SectionCDNR: "cdnr.csv", query.SectionCDNUR: "cdnur.csv", query.SectionNil: "exemp.csv",
		query.SectionHSNB2B: "hsn_b2b.csv", query.SectionHSNB2C: "hsn_b2c.csv", query.SectionDocs: "docs.csv",
	} {
		t.Run(file, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer

			_, err := ordersports.WriteGstr1CSV(&out, section, gstr1Return().Return)

			require.NoError(t, err)
			golden(t, file, out.Bytes())
		})
	}
}

func TestGstr1JSON_MoneyIsExactDecimal(t *testing.T) {
	t.Parallel()
	for paise, want := range map[int64]string{1: "0.01", 10000000000001: "100000000000.01"} {
		view := query.Gstr1View{Return: query.Gstr1{B2CS: []query.B2CSRow{{Gstr1Tax: query.Gstr1Tax{TaxablePaise: paise}}}}}
		var out bytes.Buffer

		_, err := ordersports.WriteGstr1JSON(&out, view)

		require.NoError(t, err)
		var file struct {
			B2CS []struct {
				Taxable json.Number `json:"txval"`
			} `json:"b2cs"`
		}
		require.NoError(t, json.Unmarshal(out.Bytes(), &file))
		require.Equal(t, want, file.B2CS[0].Taxable.String())
	}
}

func TestGstr1Files_StateADebitNoteAsADebit(t *testing.T) {
	t.Parallel()
	view := gstr1Return()
	view.Return.CDNR[0].Debit = true
	view.Return.CDNUR[0].Debit = true
	view.Return.Docs = []query.DocRow{{Nature: "Debit Note", From: "DBN-1", To: "DBN-1", Total: 1, Net: 1}}
	var out bytes.Buffer

	_, err := ordersports.WriteGstr1JSON(&out, view)

	require.NoError(t, err)
	var file struct {
		CDNR []struct {
			Notes []struct {
				Type string `json:"ntty"`
			} `json:"nt"`
		} `json:"cdnr"`
		CDNUR []struct {
			Type string `json:"ntty"`
		} `json:"cdnur"`
		Docs struct {
			Details []struct {
				Num int `json:"doc_num"`
			} `json:"doc_det"`
		} `json:"doc_issue"`
	}
	require.NoError(t, json.Unmarshal(out.Bytes(), &file))
	require.Equal(t, "D", file.CDNR[0].Notes[0].Type)
	require.Equal(t, "D", file.CDNUR[0].Type)
	require.Equal(t, 4, file.Docs.Details[0].Num)
	for _, section := range []query.Gstr1Section{query.SectionCDNR, query.SectionCDNUR} {
		out.Reset()
		_, err = ordersports.WriteGstr1CSV(&out, section, view.Return)
		require.NoError(t, err)
		require.Contains(t, out.String(), ",D,", section)
	}
}
