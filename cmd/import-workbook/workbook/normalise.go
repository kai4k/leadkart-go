package workbook

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/xuri/excelize/v2"
)

// warnLeadingZero is the warning on an HSN typed as an Excel number: an HSN may start with 0 (0401),
// which a number drops. A PIN or mobile never starts with 0 and a GSTIN holds letters.
const warnLeadingZero = "an Excel number: a leading zero may have been lost; type the HSN as text"

// leadingZeroMembers are the text members whose value may start with 0.
var leadingZeroMembers = map[string]bool{"hsn_code": true}

// errorValues are Excel's error values: a cell holding one (an error cell, or its text in an
// export) has no value.
var errorValues = map[string]bool{
	"#N/A": true, "#REF!": true, "#VALUE!": true, "#DIV/0!": true, "#NAME?": true, "#NUM!": true, "#NULL!": true,
}

// significantDigits is how many significant digits Excel keeps and shows of a number: a stored
// double's tail beyond them (0.30000000000000004) is binary noise, not data.
const significantDigits = 15

// cellKind is how Excel stored a cell.
type cellKind int

const (
	kindText   cellKind = iota // a string (shared, inline or a formula's)
	kindNumber                 // a number (dates included: Excel stores them as day numbers)
	kindBool                   // TRUE or FALSE, stored 1 or 0
	kindDate                   // an ISO 8601 date (t="d")
	kindError                  // an error value (#N/A, #REF! ...)
)

// cell is one stored cell: its kind, number format and the workbook's date system.
type cell struct {
	kind     cellKind
	numFmt   string
	date1904 bool
}

// Normalise undoes Excel's formatting of one cell of column c, and nothing more: Go parses and
// judges every value (an invalid one comes back as a note or a reason). raw is the cell's stored
// value, isNumber whether Excel stored a number, numFmt the cell's number format code.
//
//   - surrounding whitespace is trimmed, from every cell;
//   - a number is rounded to Excel's 15 significant digits;
//   - an Excel date (a number in a date format) becomes YYYY-MM-DD, or YYYY-MM in a month column;
//   - a number in a percent format is scaled by 100 (12% is stored 0.12);
//   - any other number becomes its digits: an integral number has no decimals or exponent;
//   - money text loses its grouping commas and the ₹ sign;
//   - Yes/No is lowercased;
//   - ISO 8601 date-time text in a date column becomes its date;
//   - an Excel error value (#N/A) is no value.
//
// warning is "" unless something may have been lost or looks wrong (an HSN typed as a number, an
// error value, a value outside a choice column's list).
func Normalise(c Column, raw string, isNumber bool, numFmt string) (value, warning string) {
	k := kindText
	if isNumber {
		k = kindNumber
	}
	return normalise(c, raw, cell{kind: k, numFmt: numFmt})
}

func normalise(c Column, raw string, in cell) (value, warning string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", ""
	}
	if in.kind == kindError || errorValues[strings.ToUpper(raw)] {
		return "", fmt.Sprintf("the Excel error value %s reads as empty", raw)
	}
	switch in.kind {
	case kindNumber:
		return number(c, raw, in)
	case kindBool:
		return boolean(c, raw), ""
	case kindDate:
		if t, ok := isoTime(raw); ok {
			return dateIn(c, t), ""
		}
		return raw, ""
	default:
		return textCell(c, raw)
	}
}

// textCell is a text cell of column c.
func textCell(c Column, raw string) (value, warning string) {
	switch c.Type {
	case Money:
		return moneyText(raw), ""
	case YesNo:
		return strings.ToLower(raw), ""
	case Date, Month:
		if strings.Contains(raw, "T") {
			if t, ok := isoTime(raw); ok {
				return dateIn(c, t), ""
			}
		}
	case Choice:
		for _, ch := range c.Choices {
			if strings.EqualFold(ch, raw) {
				return raw, ""
			}
		}
		return raw, fmt.Sprintf("%q is not one of %s; LeadKart decides", raw, strings.Join(c.Choices, ", "))
	}
	return raw, ""
}

// boolean is a TRUE/FALSE cell: yes or no in a Yes/No column, else Excel's own TRUE or FALSE.
func boolean(c Column, raw string) string {
	on := raw == "1" || strings.EqualFold(raw, "true")
	switch {
	case c.Type == YesNo && on:
		return "yes"
	case c.Type == YesNo:
		return "no"
	case on:
		return "TRUE"
	default:
		return "FALSE"
	}
}

// isoTime reads ISO 8601 date or date-time text.
func isoTime(s string) (time.Time, bool) {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999", "2006-01-02T15:04", time.DateOnly} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// dateIn is t as column c holds a date: YYYY-MM in a month column, else YYYY-MM-DD.
func dateIn(c Column, t time.Time) string {
	if c.Type == Month {
		return t.Format("2006-01")
	}
	return t.Format(time.DateOnly)
}

// number is an Excel number as text.
func number(c Column, raw string, in cell) (value, warning string) {
	f, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsInf(f, 0) || math.IsNaN(f) {
		return raw, ""
	}
	if isDateFormat(in.numFmt) {
		if t, err := excelize.ExcelDateToTime(f, in.date1904); err == nil {
			return dateIn(c, t), ""
		}
	}
	if isPercentFormat(in.numFmt) {
		f *= 100
	}
	value = digits(f)
	if leadingZeroMembers[c.Member] {
		warning = warnLeadingZero
	}
	return value, warning
}

// digits is f rounded to Excel's 15 significant digits, written without an exponent, and with no
// decimals when it is integral.
func digits(f float64) string {
	rounded, err := strconv.ParseFloat(strconv.FormatFloat(f, 'g', significantDigits, 64), 64)
	if err != nil {
		rounded = f
	}
	if rounded == 0 {
		rounded = 0 // no "-0"
	}
	return strconv.FormatFloat(rounded, 'f', -1, 64)
}

// groupedAmount is an amount whose commas group thousands, the Indian way or the Western way.
var groupedAmount = regexp.MustCompile(`^-?(\d{1,2}(,\d{2})*,\d{3}|\d{1,3}(,\d{3})+)(\.\d+)?$`)

// moneyText drops the ₹ sign and the grouping commas of a money cell typed as text. Any other comma
// stays, so the server refuses "12,50" rather than reading 1250.
func moneyText(raw string) string {
	s := strings.TrimSpace(strings.ReplaceAll(raw, "₹", ""))
	if groupedAmount.MatchString(s) {
		return strings.ReplaceAll(s, ",", "")
	}
	return s
}

// formatCode is a number format code without its quoted text, bracketed sections ([$-409], [Red])
// and escaped characters, lowercased: the parts that format the number.
func formatCode(code string) string {
	var b strings.Builder
	quoted, bracket, escaped := false, false, false
	for _, r := range strings.ToLower(code) {
		switch {
		case escaped:
			escaped = false
		case quoted:
			quoted = r != '"'
		case bracket:
			bracket = r != ']'
		case r == '\\':
			escaped = true
		case r == '"':
			quoted = true
		case r == '[':
			bracket = true
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// isDateFormat reports whether an Excel number format code shows a date: it has a day, month or
// year part. A format of minutes and seconds only (mm:ss) is a time, not a date.
func isDateFormat(code string) bool {
	plain := formatCode(code)
	if strings.ContainsAny(plain, "dy") {
		return true
	}
	return strings.Contains(plain, "m") && !strings.ContainsAny(plain, "hs")
}

// isPercentFormat reports whether an Excel number format code shows a percent (0%, 0.00%): Excel
// stores 12% as 0.12.
func isPercentFormat(code string) bool { return strings.Contains(formatCode(code), "%") }
