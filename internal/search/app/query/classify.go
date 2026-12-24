// Package query holds the reads of global record search: it composes the modules' own searches, which
// the composition root hands it as [Group]s, and owns no data.
package query

import (
	"strings"

	"github.com/leadkart/leadkart-go/internal/common/listquery"
)

// Shape is what a typed search looks like. A search can look like more than one thing (digits are a
// phone and a document number), so it is a set.
type Shape uint8

// The shapes a search is read as.
const (
	ShapePhone Shape = 1 << iota
	ShapeNumber
	ShapeGSTIN
	ShapeText
)

// Has reports whether s holds any of the shapes in x.
func (s Shape) Has(x Shape) bool { return s&x != 0 }

const gstinLength = 15

// classify reads the shape of a trimmed search. It returns no rewritten text: each module normalises
// its own, so a cheque number keeps its leading zeros.
func classify(q string) Shape {
	digits, letters := 0, 0
	for _, r := range q {
		switch {
		case r >= '0' && r <= '9':
			digits++
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z'):
			letters++
		}
	}
	if letters > 0 && isGSTIN(q) {
		return ShapeGSTIN | ShapeText
	}
	_, err := listquery.ParsePhone(q)
	switch {
	case digits == len(q) && err == nil:
		return ShapePhone | ShapeNumber
	case digits == len(q):
		return ShapeNumber
	case err == nil && letters == 0:
		return ShapePhone
	case digits > 0:
		return ShapeText | ShapeNumber
	}
	return ShapeText
}

// isGSTIN reports the printed form of a GSTIN: two digits, then thirteen letters or digits.
func isGSTIN(q string) bool {
	if len(q) != gstinLength {
		return false
	}
	for i, r := range strings.ToUpper(q) {
		digit := r >= '0' && r <= '9'
		if !digit && (i < 2 || r < 'A' || r > 'Z') {
			return false
		}
	}
	return true
}
