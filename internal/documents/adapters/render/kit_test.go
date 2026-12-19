package render

import (
	"bytes"
	"flag"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/documents/app/printdoc"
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
