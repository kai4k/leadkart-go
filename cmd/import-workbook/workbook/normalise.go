package workbook

import (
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

// Normalise undoes Excel's formatting of one cell of column c, and nothing more: Go parses and
// judges every value (an invalid one comes back as a note or a reason). raw is the cell's stored
// value, isNumber whether Excel stored a number, numFmt the cell's number format code.
//
//   - surrounding whitespace is trimmed, from every cell;
//   - an Excel date (a number in a date format) becomes YYYY-MM-DD, or YYYY-MM in a month column;
//   - any other number becomes its digits: an integral number has no decimals or exponent;
//   - money text loses its grouping commas and the ₹ sign;
//   - Yes/No is lowercased.
//
// warning is "" unless something may have been lost (an HSN typed as a number).
func Normalise(c Column, raw string, isNumber bool, numFmt string) (value, warning string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", ""
	}
	if isNumber {
		return number(c, raw, numFmt)
	}
	switch c.Type {
	case Money:
		return moneyText(raw), ""
	case YesNo:
		return strings.ToLower(raw), ""
	default:
		return raw, ""
	}
}

// number is an Excel number as text.
func number(c Column, raw, numFmt string) (value, warning string) {
	f, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return raw, ""
	}
	if isDateFormat(numFmt) {
		if t, err := excelize.ExcelDateToTime(f, false); err == nil {
			if c.Type == Month {
				return t.Format("2006-01"), ""
			}
			return t.Format(time.DateOnly), ""
		}
	}
	value = strconv.FormatFloat(f, 'f', -1, 64)
	if leadingZeroMembers[c.Member] {
		warning = warnLeadingZero
	}
	return value, warning
}

// moneyText drops the ₹ sign and the grouping commas (Indian or Western) of a money cell typed as text.
func moneyText(raw string) string {
	s := strings.ReplaceAll(raw, "₹", "")
	s = strings.ReplaceAll(s, ",", "")
	return strings.TrimSpace(s)
}

// isDateFormat reports whether an Excel number format code shows a date: it has a day, month or
// year part outside its quoted text, bracketed sections ([$-409], [Red]) and escaped characters. A
// format of minutes and seconds only (mm:ss) is a time, not a date.
func isDateFormat(code string) bool {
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
	plain := b.String()
	if strings.ContainsAny(plain, "dy") {
		return true
	}
	return strings.Contains(plain, "m") && !strings.ContainsAny(plain, "hs")
}
