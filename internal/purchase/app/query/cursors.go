package query

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/pagination"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// The purchase lists' cursor bindings: a cursor is a position in the list as it was filtered, so each binding holds
// the list, the company and every filter of the request, the search text as typed. The HTTP decode and the mint
// (the reader, or the handler) build theirs here, so the two cannot differ.

// Cursors binds the supplier list's cursors.
func (f SupplierFilter) Cursors(tenantID tenant.ID, q string) pagination.Binding {
	return pagination.BindTenant(pagination.ListPurchaseSuppliers, tenantID).With("active", f.Active, "kind", f.Kind, "missing", f.Missing, "q", q)
}

// StatementCursors binds one supplier's statement.
func StatementCursors(tenantID tenant.ID, supplierID string) pagination.Binding {
	return pagination.BindTenant(pagination.ListPurchaseStatement, tenantID).With("supplier_id", supplierID)
}

// MaterialCursors binds the material list's cursors.
func MaterialCursors(tenantID tenant.ID, active string) pagination.Binding {
	return pagination.BindTenant(pagination.ListPurchaseMaterials, tenantID).With("active", active)
}

// MovementCursors binds one material's ledger.
func MovementCursors(tenantID tenant.ID, materialID string) pagination.Binding {
	return pagination.BindTenant(pagination.ListPurchaseMaterialMoves, tenantID).With("material_id", materialID)
}

// OrderCursors binds the order list's cursors to the states its view names ([OrderFilter.States]).
func OrderCursors(tenantID tenant.ID, states []string, supplierID, q string) pagination.Binding {
	return pagination.BindTenant(pagination.ListPurchaseOrders, tenantID).With("states", strings.Join(states, ","), "supplier_id", supplierID, "q", q)
}

// Cursors binds the receipt list's cursors. To bill holds received receipts only, so asking it for them is no other list.
func (f ReceiptFilter) Cursors(tenantID tenant.ID, q string) pagination.Binding {
	toBill, status := "", f.Status
	if f.ToBill {
		toBill = strconv.FormatBool(true)
		if status == "received" {
			status = ""
		}
	}
	return pagination.BindTenant(pagination.ListPurchaseReceipts, tenantID).With("to_bill", toBill, "supplier_id", f.Supplier, "status", status, "q", q)
}

// Cursors binds the bill list's cursors.
func (f BillFilter) Cursors(tenantID tenant.ID, q string) pagination.Binding {
	return pagination.BindTenant(pagination.ListPurchaseBills, tenantID).With("supplier_id", f.Supplier, "status", f.Status, "q", q)
}

// Cursors binds the payables' cursors. A bucket is days past due on Today, so with one the day is bound too.
func (f PayablesFilter) Cursors(tenantID tenant.ID) pagination.Binding {
	today := ""
	if f.Bucket != "" {
		today = day(f.Today)
	}
	return pagination.BindTenant(pagination.ListPurchasePayables, tenantID).With("bucket", f.Bucket, "today", today, "supplier_id", f.Supplier, "missing", f.Missing)
}

// Cursors binds the payment list's cursors (its sort is bound beside them).
func (f PaymentFilter) Cursors(tenantID tenant.ID, q string) pagination.Binding {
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
	return pagination.BindTenant(pagination.ListPurchasePayments, tenantID).With("supplier_id", f.SupplierID, "status", set(f.Statuses),
		"method", set(f.Methods), "paid_from", end(f.PaidFrom), "paid_to", end(f.PaidTo), "q", q)
}

// Cursors binds the credit-application list's cursors.
func (f CreditApplicationFilter) Cursors(tenantID tenant.ID) pagination.Binding {
	return pagination.BindTenant(pagination.ListPurchaseCreditApps, tenantID).With("party_id", f.PartyID, "source_id", f.SourceID, "target_id", f.TargetID)
}

// DebitNoteCursors binds the debit-note list's cursors.
func DebitNoteCursors(tenantID tenant.ID, supplierID, q string) pagination.Binding {
	return pagination.BindTenant(pagination.ListPurchaseDebitNotes, tenantID).With("supplier_id", supplierID, "q", q)
}

// Cursors binds the challan list's cursors. The dates are the resolved ones, so a return-due page of yesterday is
// not resumed today.
func (f ChallanFilter) Cursors(tenantID tenant.ID, q string) pagination.Binding {
	open := ""
	if f.OpenOnly {
		open = strconv.FormatBool(true)
	}
	return pagination.BindTenant(pagination.ListPurchaseJobWork, tenantID).With("open", open, "job_worker_id", f.JobWorker,
		"sent_after", day(f.SentAfter), "sent_by", day(f.SentBy), "q", q)
}

// day is a filter's date in a binding; a zero one is unset.
func day(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.DateOnly)
}
