package tablehttp

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"time"
)

// Kind is what a column holds; it decides how every format renders it.
type Kind string

// The kinds. Money is paise and a rate is basis points.
const (
	KindText     Kind = "text"
	KindDate     Kind = "date"
	KindMoney    Kind = "money"
	KindQuantity Kind = "quantity"
	KindRate     Kind = "rate"
	KindFlag     Kind = "flag"
)

// Cell is one typed value. The zero Cell is empty.
type Cell struct {
	kind Kind
	text string
	n    int64
	date time.Time
	flag bool
	set  bool
}

// Text is a text cell.
func Text(s string) Cell { return Cell{kind: KindText, text: s, set: true} }

// Date is a business day; the zero time is an empty cell.
func Date(t time.Time) Cell { return Cell{kind: KindDate, date: t, set: !t.IsZero()} }

// Money is an amount in paise.
func Money(paise int64) Cell { return Cell{kind: KindMoney, n: paise, set: true} }

// Quantity is a count.
func Quantity(n int64) Cell { return Cell{kind: KindQuantity, n: n, set: true} }

// Rate is a rate in basis points.
func Rate(bps int) Cell { return Cell{kind: KindRate, n: int64(bps), set: true} }

// Flag is a yes or no.
func Flag(b bool) Cell { return Cell{kind: KindFlag, flag: b, set: true} }

// Empty is a cell of kind k with no value.
func Empty(k Kind) Cell { return Cell{kind: k} }

// JSON is the cell's value in a report: a string, an int64, a bool or nil.
func (c Cell) JSON() any {
	if !c.set {
		return nil
	}
	switch c.kind {
	case KindMoney, KindQuantity, KindRate:
		return c.n
	case KindFlag:
		return c.flag
	}
	return c.CSV()
}

// CSV is the cell's text in a CSV file: rupees with two decimals, an ISO date,
// a percentage, Yes or No. A text is as it is; the writer neutralises it.
func (c Cell) CSV() string {
	if !c.set {
		return ""
	}
	switch c.kind {
	case KindDate:
		return c.date.Format(time.DateOnly)
	case KindMoney:
		return rupees(c.n)
	case KindQuantity:
		return strconv.FormatInt(c.n, 10)
	case KindRate:
		return strconv.FormatFloat(float64(c.n)/100, 'f', -1, 64)
	case KindFlag:
		if c.flag {
			return "Yes"
		}
		return "No"
	}
	return c.text
}

func rupees(paise int64) string {
	sign := ""
	if paise < 0 {
		sign, paise = "-", -paise
	}
	return fmt.Sprintf("%s%d.%02d", sign, paise/100, paise%100)
}

// ColumnMeta describes a column: its wire key, its header, its kind, whether it
// is totalled, and how early a narrow table drops it (1 is kept longest).
type ColumnMeta struct {
	Key      string `json:"key"`
	Label    string `json:"label"`
	Kind     Kind   `json:"kind"`
	Total    bool   `json:"total"`
	Priority int    `json:"priority"`
	// Sortable and Compare are set by a [Report]: the column can be sorted by, or has a comparison.
	Sortable bool `json:"sortable,omitempty"`
	Compare  bool `json:"compare,omitempty"`
}

// Column is a column of rows of type T.
type Column[T any] struct { // arch-test:bare-any-generic — T is a list's row DTO; it is only handed to the column's Value.
	ColumnMeta
	Value func(T) Cell
}

// refKey is the member of a report row that names its record.
const refKey = "ref"

var columnKeyPattern = regexp.MustCompile(`^[a-z][a-z0-9]*(_[a-z0-9]+)*$`)

// CheckColumns refuses a column list that cannot be rendered; each module's
// test runs it over its lists.
func CheckColumns[T any](cols []Column[T]) error { // arch-test:bare-any-generic — T is a list's row DTO; it is only handed to the column's Value.
	if len(cols) == 0 {
		return errors.New("tablehttp: no columns")
	}
	seen := map[string]bool{refKey: true}
	for _, c := range cols {
		var fault string
		switch {
		case !columnKeyPattern.MatchString(c.Key):
			fault = "the key is not snake_case"
		case seen[c.Key]:
			fault = "the key is taken"
		case c.Label == "":
			fault = "no label"
		case c.Priority < 1 || c.Priority > 3:
			fault = "the priority is not 1 to 3"
		case c.Kind != KindText && c.Kind != KindDate && c.Kind != KindMoney && c.Kind != KindQuantity && c.Kind != KindRate && c.Kind != KindFlag:
			fault = "unknown kind"
		case c.Total && c.Kind != KindMoney && c.Kind != KindQuantity:
			fault = "only money and quantity are totalled"
		case c.Value == nil:
			fault = "no value"
		}
		if fault != "" {
			return fmt.Errorf("tablehttp: column %q: %s", c.Key, fault)
		}
		seen[c.Key] = true
	}
	return nil
}
