package listquery

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Param is the kind of value one query key holds where it is stored, as a saved view's URL: a
// closed set, a date, a number, a flag or a record id. There is no free-text kind, so a typed name
// or phone number has nowhere to go. The zero Param accepts nothing.
type Param struct {
	kind     paramKind
	values   []string // enum
	min, max int64    // number; max is the longest run of digits
}

// instantRE is the shape of an Instant; time.Parse alone takes a fraction of any length.
var instantRE = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d{1,3})?(Z|[+-]\d\d:\d\d)$`)

type paramKind uint8

const (
	paramEnum paramKind = iota + 1
	paramDate
	paramInstant
	paramBool
	paramNumber
	paramDigits
	paramID
)

// Enum is one of a closed set of values.
func Enum(values ...string) Param { return Param{kind: paramEnum, values: values} }

// Date is a calendar date, YYYY-MM-DD.
func Date() Param { return Param{kind: paramDate} }

// Instant is an RFC 3339 date-time with at most milliseconds, as Date.toISOString writes it: a longer
// fraction could carry a phone number.
func Instant() Param { return Param{kind: paramInstant} }

// Bool is "true" or "false".
func Bool() Param { return Param{kind: paramBool} }

// Number is a whole number from minimum to maximum, written without sign or leading zero.
func Number(minimum, maximum int64) Param {
	return Param{kind: paramNumber, min: minimum, max: maximum}
}

// Digits is a code of one to longest digits, leading zeros kept (an HSN prefix).
func Digits(longest int) Param { return Param{kind: paramDigits, max: int64(longest)} }

// ID is a record's canonical UUID. Never declare it for a key that names a person or a member:
// those are page state.
func ID() Param { return Param{kind: paramID} }

// Values are an Enum's values; nil for every other kind.
func (p Param) Values() []string { return slices.Clone(p.values) }

// IsDeclared reports whether p can accept any value at all.
func (p Param) IsDeclared() bool { return p.kind != 0 && (p.kind != paramEnum || len(p.values) > 0) }

// Accepts reports whether value is of p's kind.
func (p Param) Accepts(value string) bool {
	switch p.kind {
	case paramEnum:
		return slices.Contains(p.values, value)
	case paramDate:
		_, err := time.Parse(time.DateOnly, value)
		return err == nil
	case paramInstant:
		_, err := time.Parse(time.RFC3339, value)
		return err == nil && instantRE.MatchString(value)
	case paramBool:
		return value == "true" || value == "false"
	case paramNumber:
		n, err := strconv.ParseInt(value, 10, 64)
		return err == nil && n >= p.min && n <= p.max && strconv.FormatInt(n, 10) == value
	case paramDigits:
		return value != "" && int64(len(value)) <= p.max && strings.Trim(value, "0123456789") == ""
	case paramID:
		id, err := uuid.Parse(value)
		return err == nil && id.String() == value
	}
	return false
}
