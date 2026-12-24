package query

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
)

// The purchase lists' filters in their cursor bindings: a cursor is a position in the list as it was filtered,
// so each binding holds the list, the company and every filter of the request, the search text as typed. The
// HTTP decode and the mint (the reader, or the handler) each name their list's key and scope on base and add
// the filters here, so the two cannot differ.

// Filtered binds the supplier list's cursors.
func (f SupplierFilter) Filtered(base pagination.Binding, q string) pagination.Binding {
	return base.With("active", f.Active, "kind", f.Kind, "missing", f.Missing, "q", q)
}

// StatementFiltered binds one supplier's statement.
func StatementFiltered(base pagination.Binding, supplierID string) pagination.Binding {
	return base.With("supplier_id", supplierID)
}

// MaterialsFiltered binds the material list's cursors.
func MaterialsFiltered(base pagination.Binding, active string) pagination.Binding {
	return base.With("active", active)
}

// MovementsFiltered binds one material's ledger.
func MovementsFiltered(base pagination.Binding, materialID string) pagination.Binding {
	return base.With("material_id", materialID)
}

// OrdersFiltered binds the order list's cursors to the states its view names ([OrderFilter.States]).
func OrdersFiltered(base pagination.Binding, states []string, f OrderFilter, q string) pagination.Binding {
	return base.With("states", strings.Join(states, ","), "supplier_id", f.Supplier,
		"date_from", day(f.Dates.From), "date_to", day(f.Dates.To), "q", q)
}

// Filtered binds the receipt list's cursors. To bill holds received receipts only, so asking it for them is no other list.
func (f ReceiptFilter) Filtered(base pagination.Binding, q string) pagination.Binding {
	toBill, status := "", f.Status
	if f.ToBill {
		toBill = strconv.FormatBool(true)
		if status == "received" {
			status = ""
		}
	}
	return base.With("to_bill", toBill, "supplier_id", f.Supplier, "status", status,
		"date_from", day(f.Dates.From), "date_to", day(f.Dates.To), "q", q)
}

// Filtered binds the bill list's cursors.
func (f BillFilter) Filtered(base pagination.Binding, q string) pagination.Binding {
	return base.With("supplier_id", f.Supplier, "status", f.Status,
		"bill_from", day(f.Dates.From), "bill_to", day(f.Dates.To), "q", q)
}

// Filtered binds the payables' cursors. A bucket is days past due on Today, so with one the day is bound too.
func (f PayablesFilter) Filtered(base pagination.Binding) pagination.Binding {
	today := ""
	if f.Bucket != "" {
		today = day(f.Today)
	}
	return base.With("bucket", f.Bucket, "today", today, "supplier_id", f.Supplier, "missing", f.Missing)
}

// Filtered binds the payment list's cursors (its sort is bound beside them).
func (f PaymentFilter) Filtered(base pagination.Binding, q string) pagination.Binding {
	set := func(v []string) string {
		s := slices.Clone(v)
		slices.Sort(s)
		return strings.Join(slices.Compact(s), ",")
	}
	end := func(t *time.Time) string {
		if t == nil {
			return ""
		}
		return day(*t)
	}
	return base.With("supplier_id", f.SupplierID, "status", set(f.Statuses),
		"method", set(f.Methods), "paid_from", end(f.PaidFrom), "paid_to", end(f.PaidTo), "q", q)
}

// Filtered binds the credit-application list's cursors.
func (f CreditApplicationFilter) Filtered(base pagination.Binding) pagination.Binding {
	return base.With("party_id", f.PartyID, "source_id", f.SourceID, "target_id", f.TargetID)
}

// DebitNotesFiltered binds the debit-note list's cursors.
func DebitNotesFiltered(base pagination.Binding, supplierID, q string) pagination.Binding {
	return base.With("supplier_id", supplierID, "q", q)
}

// Filtered binds the challan list's cursors. The dates are the resolved ones, so a return-due page of yesterday is
// not resumed today.
func (f ChallanFilter) Filtered(base pagination.Binding, q string) pagination.Binding {
	open := ""
	if f.OpenOnly {
		open = strconv.FormatBool(true)
	}
	return base.With("open", open, "job_worker_id", f.JobWorker,
		"sent_after", day(f.SentAfter), "sent_by", day(f.SentBy), "q", q)
}

// day is a filter's date in a binding; a zero one is unset.
func day(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.DateOnly)
}
