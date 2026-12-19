package invoicenumber_test

import (
	"errors"
	"testing"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/reportperiod"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber/invoicenumbertest"
)

func TestParseFinancialYear_HappyPath(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"2026-27", "2099-00", "2000-01"} {
		got, err := invoicenumber.ParseFinancialYear(raw)
		if err != nil {
			t.Errorf("ParseFinancialYear(%q) err=%v want nil", raw, err)
		}
		if got.String() != raw {
			t.Errorf("ParseFinancialYear(%q) got %s", raw, got)
		}
	}
}

func TestParseFinancialYear_Rejects(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{
		"",
		"2026",
		"2026-26",   // tail not (startYear+1)%100
		"2026-2027", // wrong format
		"2026/27",   // wrong separator
		"FY26-27",   // not numeric
		"2026-50",   // bad tail
	} {
		if _, err := invoicenumber.ParseFinancialYear(raw); !errors.Is(err, invoicenumber.ErrInvalid) {
			t.Errorf("ParseFinancialYear(%q): got %v want ErrInvalid", raw, err)
		}
	}
}

func TestFromDate(t *testing.T) {
	t.Parallel()
	cases := []struct {
		date time.Time
		want invoicenumber.FinancialYear
	}{
		{time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC), "2026-27"},
		{time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC), "2026-27"},
		{time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), "2026-27"},
		{time.Date(2027, 3, 31, 23, 59, 59, 0, time.UTC), "2026-27"},
		{time.Date(2027, 4, 1, 0, 0, 0, 0, time.UTC), "2027-28"},
		{time.Date(2099, 4, 1, 0, 0, 0, 0, time.UTC), "2099-00"},
	}
	for _, c := range cases {
		got := invoicenumber.FromDate(c.date)
		if got != c.want {
			t.Errorf("FromDate(%s) got %s want %s", c.date.Format(time.DateOnly), got, c.want)
		}
	}
}

// TestFinancialYearAt pins the year of a document to the company's business day, never UTC's:
// at IST (330 minutes east) the new year starts at 1 April 00:00 IST, which is 31 March 18:30 UTC.
func TestFinancialYearAt(t *testing.T) {
	t.Parallel()
	ist := time.FixedZone("IST", 330*60)
	cases := []struct {
		name string
		at   time.Time
		want invoicenumber.FinancialYear
	}{
		{"31 Mar 23:59:59 IST", time.Date(2027, 3, 31, 23, 59, 59, 0, ist), "2026-27"},
		{"1 Apr 00:00 IST", time.Date(2027, 4, 1, 0, 0, 0, 0, ist), "2027-28"},
		{"1 Apr 05:29 IST (still 31 Mar in UTC)", time.Date(2027, 4, 1, 5, 29, 0, 0, ist), "2027-28"},
		{"1 Apr 05:30 IST", time.Date(2027, 4, 1, 5, 30, 0, 0, ist), "2027-28"},
		{"the UTC instant of 1 Apr 00:00 IST", time.Date(2027, 3, 31, 18, 30, 0, 0, time.UTC), "2027-28"},
		{"the UTC instant one second earlier", time.Date(2027, 3, 31, 18, 29, 59, 0, time.UTC), "2026-27"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := invoicenumber.FinancialYearAt(c.at, 330); got != c.want {
				t.Errorf("FinancialYearAt(%s, 330) = %s, want %s", c.at.UTC().Format(time.RFC3339), got, c.want)
			}
		})
	}
	// At UTC itself the year turns at UTC midnight.
	if got := invoicenumber.FinancialYearAt(time.Date(2027, 3, 31, 23, 59, 0, 0, time.UTC), 0); got != "2026-27" {
		t.Errorf("FinancialYearAt(31 Mar 23:59 UTC, 0) = %s, want 2026-27", got)
	}
}

func TestNewInSeries_Format(t *testing.T) {
	t.Parallel()
	cases := []struct {
		kind   invoicenumber.Kind
		prefix string
		fy     invoicenumber.FinancialYear
		seq    int64
		want   string
	}{
		{invoicenumber.KindInvoice, "INV", "2026-27", 47, "INV/26-27/00047"},
		{invoicenumber.KindCreditNote, "CDN", "2026-27", 1, "CDN/26-27/00001"},
		{invoicenumber.KindCancellationNote, "CN", "2026-27", 1234, "CN/26-27/01234"},
		{invoicenumber.KindInvoice, "INV", "2026-27", 99999, "INV/26-27/99999"},
		{invoicenumber.KindInvoice, "INV", "2026-27", 100000, "INV/26-27/100000"}, // widens while it fits 16
	}
	for _, c := range cases {
		n, err := invoicenumber.NewInSeries(invoicenumber.Series{Kind: c.kind, Prefix: c.prefix, FinancialYear: c.fy}, c.seq)
		if err != nil {
			t.Fatalf("NewInSeries(%s, %s, %s, %d): %v", c.kind, c.prefix, c.fy, c.seq, err)
		}
		if got := n.String(); got != c.want {
			t.Errorf("Number(%s, %s, %d).String() got %s want %s", c.kind, c.fy, c.seq, got, c.want)
		}
		if n.Kind() != c.kind || n.FinancialYear() != c.fy || n.Seq() != c.seq {
			t.Errorf("Number getters mismatch for %s/%s/%d", c.kind, c.fy, c.seq)
		}
	}
}

func TestNewInSeries_Rejects(t *testing.T) {
	t.Parallel()
	series := func(k invoicenumber.Kind, fy invoicenumber.FinancialYear) invoicenumber.Series {
		return invoicenumber.Series{Kind: k, Prefix: "INV", FinancialYear: fy}
	}
	if _, err := invoicenumber.NewInSeries(series("garbage", "2026-27"), 1); !errors.Is(err, invoicenumber.ErrInvalid) {
		t.Errorf("invalid kind: got %v want ErrInvalid", err)
	}
	if _, err := invoicenumber.NewInSeries(series(invoicenumber.KindInvoice, ""), 1); !errors.Is(err, invoicenumber.ErrInvalid) {
		t.Errorf("zero fy: got %v want ErrInvalid", err)
	}
	if _, err := invoicenumber.NewInSeries(series(invoicenumber.KindInvoice, "2026-27"), 0); !errors.Is(err, invoicenumber.ErrInvalid) {
		t.Errorf("zero seq: got %v want ErrInvalid", err)
	}
	if _, err := invoicenumber.NewInSeries(series(invoicenumber.KindInvoice, "2026-27"), -1); !errors.Is(err, invoicenumber.ErrInvalid) {
		t.Errorf("negative seq: got %v want ErrInvalid", err)
	}
}

// The prefix of a kind is the company's: doc.invoice_prefix, doc.credit_note_prefix, and CN for a
// cancellation note; a company that never set one prints the policy defaults.
func TestPrefixFor(t *testing.T) {
	t.Parallel()
	d := commercepolicy.Default()
	for k, want := range map[invoicenumber.Kind]string{
		invoicenumber.KindInvoice: "INV", invoicenumber.KindCreditNote: "CDN", invoicenumber.KindCancellationNote: "CN",
	} {
		if got := invoicenumber.PrefixFor(d, k); got != want {
			t.Errorf("PrefixFor(default, %s) = %q, want %q", k, got, want)
		}
	}
	p := commercepolicy.Default()
	p.Doc.InvoicePrefix, p.Doc.CreditNotePrefix = "TAX1", "CR"
	if invoicenumber.PrefixFor(p, invoicenumber.KindInvoice) != "TAX1" || invoicenumber.PrefixFor(p, invoicenumber.KindCreditNote) != "CR" ||
		invoicenumber.PrefixFor(p, invoicenumber.KindCancellationNote) != commercepolicy.CancellationNotePrefix {
		t.Error("PrefixFor must read the company's prefixes")
	}
}

// The test helper builds a number through the production path: the default policy's prefix.
func TestNumberHelper_PrintsThePolicyDefaults(t *testing.T) {
	t.Parallel()
	if got := invoicenumbertest.Number(invoicenumber.KindCreditNote, "2026-27", 3).String(); got != "CDN/26-27/00003" {
		t.Errorf("invoicenumbertest.Number = %s, want CDN/26-27/00003", got)
	}
}

func TestFinancialYear_Short(t *testing.T) {
	t.Parallel()
	for fy, want := range map[invoicenumber.FinancialYear]string{"2026-27": "26-27", "2099-00": "99-00", "2000-01": "00-01"} {
		if got := fy.Short(); got != want {
			t.Errorf("%s.Short() = %q, want %q", fy, got, want)
		}
	}
}

// S05 / Q3: the number is the company's prefix, the short financial year and a five-digit serial, at
// most 16 characters (CGST Rule 46(b)); the series is the kind's in the year of the IST business day.
func TestSeries_ReadsThePrefixesAndTheBusinessDay(t *testing.T) {
	t.Parallel()
	p := commercepolicy.Default()
	p.Doc.InvoicePrefix, p.Doc.CreditNotePrefix = "TAX1", "CR"
	at := time.Date(2027, time.March, 31, 18, 40, 0, 0, time.UTC) // 1 April 00:10 IST
	cases := []struct {
		kind invoicenumber.Kind
		want string
	}{
		{invoicenumber.KindInvoice, "TAX1/27-28/00047"},
		{invoicenumber.KindCreditNote, "CR/27-28/00047"},
		{invoicenumber.KindCancellationNote, "CN/27-28/00047"},
	}
	for _, c := range cases {
		s := invoicenumber.Series{Kind: c.kind, Prefix: invoicenumber.PrefixFor(p, c.kind),
			FinancialYear: invoicenumber.FinancialYearAt(at, p.Expiry.BusinessDayUTCOffsetMinutes)}
		n, err := invoicenumber.NewInSeries(s, 47)
		if err != nil {
			t.Fatalf("NewInSeries(%+v): %v", s, err)
		}
		if n.String() != c.want || n.FinancialYear() != "2027-28" || n.Kind() != c.kind || n.Seq() != 47 {
			t.Errorf("%s: got %s (%s, %s, %d), want %s", c.kind, n, n.Kind(), n.FinancialYear(), n.Seq(), c.want)
		}
		if len(n.String()) > commercepolicy.MaxDocumentNumberLength {
			t.Errorf("%s is over %d characters", n, commercepolicy.MaxDocumentNumberLength)
		}
	}
}

func TestNewInSeries_RefusesANumberOverSixteenCharacters(t *testing.T) {
	t.Parallel()
	s := invoicenumber.Series{Kind: invoicenumber.KindInvoice, Prefix: "TAX1", FinancialYear: "2026-27"}
	if n, err := invoicenumber.NewInSeries(s, 99999); err != nil || n.String() != "TAX1/26-27/99999" {
		t.Fatalf("the last number that fits: %s, %v", n, err)
	}
	if _, err := invoicenumber.NewInSeries(s, 100000); !errors.Is(err, invoicenumber.ErrSeriesFull) {
		t.Errorf("TAX1/26-27/100000 is 17 characters: got %v, want ErrSeriesFull (review I1: a typed refusal, never a 500)", err)
	}
	for _, bad := range []string{"", "tax", "TA/X", "TAXES", "0INV", "1A"} {
		s.Prefix = bad
		if _, err := invoicenumber.NewInSeries(s, 1); !errors.Is(err, invoicenumber.ErrInvalid) {
			t.Errorf("prefix %q: got %v, want ErrInvalid", bad, err)
		}
	}
}

// A stored number reads back as it was printed, whatever the company's prefix is today.
func TestRestore_KeepsThePrintedNumber(t *testing.T) {
	t.Parallel()
	n := invoicenumber.Restore(invoicenumber.KindInvoice, "2026-27", 47, "TAX1/26-27/00047")
	if n.String() != "TAX1/26-27/00047" || n.Kind() != invoicenumber.KindInvoice || n.FinancialYear() != "2026-27" || n.Seq() != 47 {
		t.Errorf("Restore: got %s (%s, %s, %d)", n, n.Kind(), n.FinancialYear(), n.Seq())
	}
}

// TestFinancialYear_MatchesInvoiceNumbering pins the report period's financial
// year (ADR 0092) to the one invoices are numbered in.
func TestFinancialYear_MatchesInvoiceNumbering(t *testing.T) {
	t.Parallel()
	for _, year := range []int{2026, 2099, 2028} {
		for _, d := range []time.Time{time.Date(year, time.March, 31, 0, 0, 0, 0, time.UTC), time.Date(year, time.April, 1, 0, 0, 0, 0, time.UTC)} {
			_, _, label := reportperiod.FinancialYearOf(d)
			if want := invoicenumber.FromDate(d).String(); label != want {
				t.Errorf("%s: report year %s, invoice year %s", d.Format(time.DateOnly), label, want)
			}
		}
	}
	for _, raw := range []string{"2026-27", "2099-00", "2000-01", "", "2026", "26-27", "2026-28", "2026-2027"} {
		_, invoiceErr := invoicenumber.ParseFinancialYear(raw)
		_, _, reportErr := reportperiod.ParseFinancialYear(raw)
		if (invoiceErr == nil) != (reportErr == nil) {
			t.Errorf("%q: invoice parser %v, report parser %v", raw, invoiceErr, reportErr)
		}
	}
}
