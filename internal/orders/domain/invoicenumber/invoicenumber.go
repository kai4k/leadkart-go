// Package invoicenumber provides the gapless-number allocation primitive
// for invoices, credit notes, and cancellation notes (BRD §A-014; ADR 0063 §3).
//
// Allocation unit: (TenantID, FinancialYear, Kind). The adapter UPDATEs
// orders.invoice_number_sequences inside the surrounding tx; rollback rolls
// back the increment, preserving gaplessness. This package owns the value
// objects and the [Allocator] interface.
//
// Display format: PREFIX/YY-YY/NNNNN, e.g. INV/26-27/00047 — the company's
// prefix (doc.invoice_prefix, doc.credit_note_prefix), the short financial
// year of the IST business day and a five-digit serial: at most 16 characters
// (CGST Rule 46(b), the e-invoice system's document number). [SeriesAt]
// decides the series, [NewInSeries] prints the number.
package invoicenumber

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
)

// ErrInvalid is the sentinel for VO / input invariant violations.
var ErrInvalid = errors.New("invoicenumber: invalid")

// Kind tags the document class; each kind has its own independent sequence.
type Kind string

// Wire-stable lowercase strings matching the CHECK constraint on
// orders.invoice_number_sequences.kind.
const (
	// KindInvoice is the INV/... tax invoice issued post-packing.
	KindInvoice Kind = "invoice"
	// KindCreditNote is the CDN/... financial reversal post-delivery
	// (customer return, post-delivery cancellation).
	KindCreditNote Kind = "credit_note"
	// KindCancellationNote is the CN/... cancellation pre-delivery
	// (order cancelled after invoice but before dispatch).
	KindCancellationNote Kind = "cancellation_note"
)

// String returns the wire form.
func (k Kind) String() string { return string(k) }

// IsValid reports whether k is a known catalogue entry.
func (k Kind) IsValid() bool {
	switch k {
	case KindInvoice, KindCreditNote, KindCancellationNote:
		return true
	}
	return false
}

// Prefix returns the kind's default display prefix per BRD §A-014 — INV, CDN,
// CN, the commerce policy's defaults; a company's own comes from [SeriesAt].
func (k Kind) Prefix() string {
	switch k {
	case KindInvoice:
		return "INV"
	case KindCreditNote:
		return "CDN"
	case KindCancellationNote:
		return commercepolicy.CancellationNotePrefix
	}
	return ""
}

// FinancialYear is the Indian YYYY-YY string spanning April–March
// (BRD §A-014). Validated on construction.
type FinancialYear string

// fyPattern matches "YYYY-YY".
var fyPattern = regexp.MustCompile(`^(\d{4})-(\d{2})$`)

// String returns the underlying YYYY-YY form.
func (fy FinancialYear) String() string { return string(fy) }

// IsZero reports whether the value is unset.
func (fy FinancialYear) IsZero() bool { return fy == "" }

// ParseFinancialYear validates raw and returns a [FinancialYear] or [ErrInvalid].
func ParseFinancialYear(raw string) (FinancialYear, error) {
	m := fyPattern.FindStringSubmatch(raw)
	if m == nil {
		return "", fmt.Errorf("%w: financial year %q must be YYYY-YY", ErrInvalid, raw)
	}
	startYear, _ := strconv.Atoi(m[1])
	endYearTail, _ := strconv.Atoi(m[2])
	// tail must be (startYear+1) % 100 — handles cross-millennium (2099 → 00).
	wantTail := (startYear + 1) % 100
	if endYearTail != wantTail {
		return "", fmt.Errorf("%w: financial year %q tail must be %02d (got %02d)",
			ErrInvalid, raw, wantTail, endYearTail)
	}
	return FinancialYear(raw), nil
}

// FromDate returns the Indian financial year containing the calendar date day (April 1 – March 31).
// day is a date-only value (a business day); for an instant use [FinancialYearAt].
func FromDate(day time.Time) FinancialYear {
	year := day.Year()
	if day.Month() < time.April {
		year--
	}
	tail := (year + 1) % 100
	return FinancialYear(fmt.Sprintf("%04d-%02d", year, tail))
}

// FinancialYearAt is the financial year of a document issued at the instant at: the year of the
// company's business day then (expiry.BusinessDay at offsetMinutes east of UTC, the company's
// expiry.business_day_utc_offset_minutes), never the UTC date. An invoice issued on 1 April between
// 00:00 and 05:30 IST is in the new year.
func FinancialYearAt(at time.Time, offsetMinutes int) FinancialYear {
	return FromDate(expiry.BusinessDay(at, offsetMinutes))
}

// Short returns the two-digit form printed in a number: "26-27" for 2026-27.
func (fy FinancialYear) Short() string {
	if len(fy) != len("2026-27") {
		return string(fy)
	}
	return string(fy[2:])
}

// Series is one numbered series: the documents of a kind in a financial year,
// printed with the company's prefix. Its serial is gapless per (company, kind,
// financial year); the prefix is how it is printed.
type Series struct {
	Kind          Kind
	Prefix        string
	FinancialYear FinancialYear
}

// SeriesAt is the series a document of kind issued at the instant at belongs
// to under the company's commerce policy p: the financial year of its business
// day ([FinancialYearAt] at expiry.business_day_utc_offset_minutes) and the
// prefix the company set for the kind (doc.invoice_prefix,
// doc.credit_note_prefix; a cancellation note prints
// [commercepolicy.CancellationNotePrefix]).
func SeriesAt(p commercepolicy.Policy, kind Kind, at time.Time) Series {
	prefix := commercepolicy.CancellationNotePrefix
	switch kind {
	case KindInvoice:
		prefix = p.Doc.InvoicePrefix
	case KindCreditNote:
		prefix = p.Doc.CreditNotePrefix
	}
	return Series{Kind: kind, Prefix: prefix, FinancialYear: FinancialYearAt(at, p.Expiry.BusinessDayUTCOffsetMinutes)}
}

// prefixPattern is a printable prefix: the alphabet of the doc prefix settings.
var prefixPattern = regexp.MustCompile(`^[A-Z0-9]+$`)

// Number is an immutable allocated invoice/credit-note/cancellation number,
// printed PREFIX/YY-YY/NNNNN (INV/26-27/00047): at most
// [commercepolicy.MaxDocumentNumberLength] characters (CGST Rule 46(b), the
// e-invoice system's document number).
type Number struct {
	kind          Kind
	financialYear FinancialYear
	seq           int64
	display       string
}

// NewInSeries constructs the seq-th number of series s. seq must be the
// last_used value freshly allocated inside the surrounding tx. A number that
// would print over 16 characters (a prefix outside A-Z0-9 or too long, a
// serial past what fits) is [ErrInvalid]: it is never issued.
func NewInSeries(s Series, seq int64) (Number, error) {
	if !s.Kind.IsValid() {
		return Number{}, fmt.Errorf("%w: kind %q not in catalogue", ErrInvalid, s.Kind)
	}
	if s.FinancialYear.IsZero() {
		return Number{}, fmt.Errorf("%w: financial year required", ErrInvalid)
	}
	if seq <= 0 {
		return Number{}, fmt.Errorf("%w: seq must be positive (got %d)", ErrInvalid, seq)
	}
	if !prefixPattern.MatchString(s.Prefix) {
		return Number{}, fmt.Errorf("%w: prefix %q must be A-Z and 0-9", ErrInvalid, s.Prefix)
	}
	display := fmt.Sprintf("%s/%s/%0*d", s.Prefix, s.FinancialYear.Short(), commercepolicy.DocumentNumberSerialDigits, seq)
	if len(display) > commercepolicy.MaxDocumentNumberLength {
		return Number{}, fmt.Errorf("%w: %s is over %d characters", ErrInvalid, display, commercepolicy.MaxDocumentNumberLength)
	}
	return Number{kind: s.Kind, financialYear: s.FinancialYear, seq: seq, display: display}, nil
}

// New constructs the seq-th number of a kind's series printed with the kind's
// default prefix ([Kind.Prefix]).
func New(k Kind, fy FinancialYear, seq int64) (Number, error) {
	return NewInSeries(Series{Kind: k, Prefix: k.Prefix(), FinancialYear: fy}, seq)
}

// MustNew is the test/init-time variant of [New]; panics on invalid input.
// Never use in request paths (CLAUDE.md: MustNewX init-time only).
func MustNew(k Kind, fy FinancialYear, seq int64) Number {
	n, err := New(k, fy, seq)
	if err != nil {
		panic(err)
	}
	return n
}

// Restore rebuilds a stored number as it was printed (rehydration: no
// validation). The printed form is the legal record, so it is read back, never
// re-derived from today's prefix.
func Restore(k Kind, fy FinancialYear, seq int64, display string) Number {
	return Number{kind: k, financialYear: fy, seq: seq, display: display}
}

// Kind returns the document class.
func (n Number) Kind() Kind { return n.kind }

// FinancialYear returns the FY this number is anchored to.
func (n Number) FinancialYear() FinancialYear { return n.financialYear }

// Seq returns the per-(tenant, fy, kind) sequence number.
func (n Number) Seq() int64 { return n.seq }

// String returns the printed form, e.g. INV/26-27/00047.
func (n Number) String() string { return n.display }

// IsZero reports whether n is the zero value.
func (n Number) IsZero() bool { return n.kind == "" }

// Format is a convenience wrapper around [New] + [Number.String]
// for callers that only need the display string.
func Format(k Kind, fy FinancialYear, seq int64) (string, error) {
	n, err := New(k, fy, seq)
	if err != nil {
		return "", err
	}
	return n.String(), nil
}
