package commercepolicy_test

import (
	"slices"
	"testing"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
)

// Review I1 / m1: a changed document prefix must fit the series it continues and must not reprint a
// number the other kind's series already printed this financial year.
func TestCheckIssuedSeries(t *testing.T) {
	t.Parallel()
	before := commercepolicy.Default() // INV, CDN
	with := func(inv, cdn string) commercepolicy.Policy {
		p := commercepolicy.Default()
		p.Doc.InvoicePrefix, p.Doc.CreditNotePrefix = inv, cdn
		return p
	}
	cases := []struct {
		name   string
		after  commercepolicy.Policy
		issued commercepolicy.IssuedSeries
		want   commercepolicy.FieldErrors
	}{
		{"a 4-letter prefix past serial 99,999 cannot print the next number", with("TAX1", "CDN"),
			commercepolicy.IssuedSeries{InvoiceLastSerial: 99_999}, commercepolicy.FieldErrors{"doc.invoice_prefix": {commercepolicy.CodeSeriesTooLong}}},
		{"a 3-letter prefix still fits there", with("TAX", "CDN"),
			commercepolicy.IssuedSeries{InvoiceLastSerial: 99_999}, nil},
		{"a 4-letter prefix fits the last five-digit number", with("TAX1", "CDN"),
			commercepolicy.IssuedSeries{InvoiceLastSerial: 99_998}, nil},
		{"the credit-note series is judged on its own serial", with("INV", "CRN1"),
			commercepolicy.IssuedSeries{InvoiceLastSerial: 500_000, CreditNoteLastSerial: 100_000}, commercepolicy.FieldErrors{"doc.credit_note_prefix": {commercepolicy.CodeSeriesTooLong}}},
		{"an unchanged prefix is never judged", before,
			commercepolicy.IssuedSeries{InvoiceLastSerial: 9_999_999, InvoicePrefixes: []string{"INV"}, CreditNotePrefixes: []string{"INV"}}, nil},
		{"an invoice prefix the credit notes printed this year", with("CDN", "CR"),
			commercepolicy.IssuedSeries{CreditNotePrefixes: []string{"CDN"}}, commercepolicy.FieldErrors{"doc.invoice_prefix": {commercepolicy.CodeDuplicate}}},
		{"a credit-note prefix the invoices printed this year", with("TAX", "INV"),
			commercepolicy.IssuedSeries{InvoicePrefixes: []string{"INV"}}, commercepolicy.FieldErrors{"doc.credit_note_prefix": {commercepolicy.CodeDuplicate}}},
		{"its own series' earlier prefix is fine", with("TAX", "CDN"),
			commercepolicy.IssuedSeries{InvoicePrefixes: []string{"TAX", "INV"}}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got := commercepolicy.CheckIssuedSeries(before, c.after, c.issued)
			if len(got) != len(c.want) {
				t.Fatalf("got %v, want %v", got, c.want)
			}
			for k, codes := range c.want {
				if !slices.Equal(got[k], codes) {
					t.Errorf("%s: got %v, want %v", k, got[k], codes)
				}
			}
		})
	}
}

// DocNumberFits is the one length rule a prefix and a serial are judged by.
func TestDocNumberFits(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		prefix string
		serial int64
		want   bool
	}{{"TAX1", 99_999, true}, {"TAX1", 100_000, false}, {"INV", 100_000, true}, {"INV", 1_000_000, false}, {"A", 99_999_999, true}} {
		if got := commercepolicy.DocNumberFits(c.prefix, c.serial); got != c.want {
			t.Errorf("DocNumberFits(%s, %d) = %v, want %v", c.prefix, c.serial, got, c.want)
		}
	}
}
