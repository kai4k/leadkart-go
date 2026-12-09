package bulkimport

import (
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Row members of the per-row kinds are strings: the client only undoes Excel formatting (grouping,
// the rupee sign, numbers in text columns), and Go parses every value (ruling 14).

var (
	rupeesRE = regexp.MustCompile(`^(-?)([0-9]+)(?:\.([0-9]{1,2}))?$`)
	wholeRE  = regexp.MustCompile(`^-?[0-9]+(?:\.0+)?$`)
)

// ParseRupees reads rupees as paise: digits, at most 2 decimals, a leading minus allowed
// ("123456.50", "-2500", "0.5"). No grouping, sign or exponent; false when it is not such an
// amount or does not fit in paise.
func ParseRupees(s string) (paise int64, ok bool) {
	m := rupeesRE.FindStringSubmatch(s)
	if m == nil {
		return 0, false
	}
	whole, err := strconv.ParseInt(m[2], 10, 64)
	if err != nil || whole > (math.MaxInt64-99)/100 {
		return 0, false
	}
	frac := int64(0)
	if m[3] != "" {
		f, _ := strconv.ParseInt(m[3], 10, 64) // 1-2 digits: cannot fail
		if len(m[3]) == 1 {
			f *= 10
		}
		frac = f
	}
	paise = whole*100 + frac
	if m[1] == "-" {
		paise = -paise
	}
	return paise, true
}

// ParseWhole reads a whole number, a leading minus allowed; trailing ".0" zeros are whole ("4.0").
// A fraction is false: the caller answers [CodeNotWhole] or [CodeInvalid], never rounds.
func ParseWhole(s string) (int64, bool) {
	if !wholeRE.MatchString(s) {
		return 0, false
	}
	n, err := strconv.ParseInt(strings.SplitN(s, ".", 2)[0], 10, 64)
	return n, err == nil
}

// ParseDate reads a YYYY-MM-DD date (UTC midnight); false for any other shape or a day that does
// not exist.
func ParseDate(s string) (time.Time, bool) {
	if len(s) != len(time.DateOnly) {
		return time.Time{}, false
	}
	t, err := time.Parse(time.DateOnly, s)
	return t, err == nil
}

// ParseMonth reads a YYYY-MM month (an expiry) as its last day, UTC midnight.
func ParseMonth(s string) (time.Time, bool) {
	const layout = "2006-01"
	if len(s) != len(layout) {
		return time.Time{}, false
	}
	t, err := time.Parse(layout, s)
	if err != nil {
		return time.Time{}, false
	}
	return t.AddDate(0, 1, -1), true
}

// ParseYesNo reads Yes or No in any case; an empty cell is no value (nil) and fine.
func ParseYesNo(s string) (*bool, bool) {
	var v bool
	switch {
	case s == "":
		return nil, true
	case strings.EqualFold(s, "yes"):
		v = true
	case strings.EqualFold(s, "no"):
		v = false
	default:
		return nil, false
	}
	return &v, true
}
