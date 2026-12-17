package commercepolicy

import (
	"slices"
	"strconv"
)

// CodeSeriesTooLong refuses a document prefix under which the series' next number this financial
// year would print over [MaxDocumentNumberLength] characters.
const CodeSeriesTooLong = "series_too_long"

// IssuedSeries is what the company's invoice and credit-note series have printed in the current
// financial year: the last serial each has taken and every prefix each has printed. A changed prefix
// is judged against it ([CheckIssuedSeries]).
type IssuedSeries struct {
	InvoiceLastSerial    int64
	CreditNoteLastSerial int64
	InvoicePrefixes      []string
	CreditNotePrefixes   []string
}

// DocNumberFits reports whether a number with this prefix and serial prints within
// [MaxDocumentNumberLength] characters (PREFIX/YY-YY/ and a serial of at least
// [DocumentNumberSerialDigits] digits).
func DocNumberFits(prefix string, serial int64) bool {
	digits := max(len(strconv.FormatInt(serial, 10)), DocumentNumberSerialDigits)
	return len(prefix)+documentNumberYearPart+digits <= MaxDocumentNumberLength
}

// CheckIssuedSeries judges each document prefix that changes from before to after against the
// current financial year: the series' next number must fit ([CodeSeriesTooLong]), and the prefix
// may not be one the other series has printed, or one number would be printed twice
// ([CodeDuplicate]). An unchanged prefix is never judged. Nil means no objection.
func CheckIssuedSeries(before, after Policy, issued IssuedSeries) FieldErrors {
	errs := FieldErrors{}
	judge := func(key, was, now string, last int64, otherPrinted []string) {
		if now == was {
			return
		}
		if !DocNumberFits(now, last+1) {
			errs.add(key, CodeSeriesTooLong)
		}
		if slices.Contains(otherPrinted, now) {
			errs.add(key, CodeDuplicate)
		}
	}
	judge("doc.invoice_prefix", before.Doc.InvoicePrefix, after.Doc.InvoicePrefix, issued.InvoiceLastSerial, issued.CreditNotePrefixes)
	judge("doc.credit_note_prefix", before.Doc.CreditNotePrefix, after.Doc.CreditNotePrefix, issued.CreditNoteLastSerial, issued.InvoicePrefixes)
	if len(errs) == 0 {
		return nil
	}
	return errs
}
