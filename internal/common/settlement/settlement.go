// Package settlement is the oldest-first settlement rule and the apply-credit refusal
// vocabulary, co-used by Orders and Purchase (apply-credit spec 2026-12-14). It is pure.
package settlement

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
)

// MaxApplications is the most application lines one write carries.
const MaxApplications = 100

// OpenBill is a bill of one party that may take credit.
type OpenBill struct {
	ID               string
	DueOn            time.Time
	BillDate         time.Time
	OutstandingPaise int64
}

// Take is the amount one bill takes from the credit.
type Take struct {
	ID          string
	AmountPaise int64
}

// OldestFirst settles credit against bills by due date, then bill date, then id; each bill
// takes min(left, outstanding) and the rest stays on account. Bills owing nothing are
// skipped; takes lists only bills that take more than 0 and is never nil. The caller's
// slice is not reordered.
func OldestFirst(creditPaise int64, bills []OpenBill) (takes []Take, leftPaise int64) {
	sorted := slices.Clone(bills)
	slices.SortStableFunc(sorted, func(a, b OpenBill) int {
		return cmp.Or(a.DueOn.Compare(b.DueOn), a.BillDate.Compare(b.BillDate), strings.Compare(a.ID, b.ID))
	})
	takes = []Take{}
	left := max(creditPaise, 0)
	for _, b := range sorted {
		if left == 0 {
			break
		}
		if b.OutstandingPaise <= 0 {
			continue
		}
		take := min(left, b.OutstandingPaise)
		takes = append(takes, Take{ID: b.ID, AmountPaise: take})
		left -= take
	}
	return takes, left
}

// LineError refuses one application line; ports answer the wrapped error's code and
// errors["applications[Index].Field"] = [code].
type LineError struct {
	Index int
	Field string
	Err   error
}

func (e *LineError) Error() string {
	return fmt.Sprintf("applications[%d].%s: %v", e.Index, e.Field, e.Err)
}

func (e *LineError) Unwrap() error { return e.Err }
