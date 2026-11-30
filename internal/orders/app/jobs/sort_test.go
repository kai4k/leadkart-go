package jobs_test

import (
	"slices"
	"strings"

	"github.com/leadkart/leadkart-go/internal/orders/app/jobs"
)

// sortRows orders rows by (due date, invoice id), the order the scan's keyset reads.
func sortRows(rows []jobs.AlertCandidate) {
	slices.SortFunc(rows, func(a, b jobs.AlertCandidate) int {
		if c := a.DueOn.Compare(b.DueOn); c != 0 {
			return c
		}
		return strings.Compare(a.InvoiceID, b.InvoiceID)
	})
}
