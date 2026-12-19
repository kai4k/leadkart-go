package kind

import (
	"errors"
	"slices"
)

// ErrUnknown means no document of that kind exists.
var ErrUnknown = errors.New("kind: unknown document kind")

var all = []Slug{
	Invoice, CreditNote, Receipt, DepositSlip, PackingSlip,
	CustomerStatement, PurchaseOrder, DebitNote, JobWorkChallan,
}

// Parse reads the kind of a path segment (ErrUnknown).
func Parse(s string) (Slug, error) {
	if !slices.Contains(all, Slug(s)) {
		return "", ErrUnknown
	}
	return Slug(s), nil
}
