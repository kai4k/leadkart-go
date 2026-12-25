package ports

import (
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/company"
	"github.com/leadkart/leadkart-go/internal/purchase/domain/docnumber"
)

// exportColumn is one column of a list's file.
func exportColumn[T any](key, label string, kind tablehttp.Kind, priority int, value func(T) tablehttp.Cell) tablehttp.Column[T] { // arch-test:bare-any-generic — T is a list's row view; it is only handed to value.
	return tablehttp.Column[T]{ColumnMeta: tablehttp.ColumnMeta{Key: key, Label: label, Kind: kind, Priority: priority}, Value: value}
}

// summed is a column the sheet's Total row adds up.
func summed[T any](c tablehttp.Column[T]) tablehttp.Column[T] { // arch-test:bare-any-generic — passed through.
	c.Total = true
	return c
}

// ageingBucketLabel names the ageing bucket of a payable by its days past due, as [query.PayablesFilter] cuts them.
func ageingBucketLabel(daysPastDue int) string {
	switch {
	case daysPastDue < 1:
		return "Not due"
	case daysPastDue <= 15:
		return "1-15 days"
	case daysPastDue <= 30:
		return "16-30 days"
	case daysPastDue <= 60:
		return "31-60 days"
	}
	return "Over 60 days"
}

func payableExportColumns(int) []tablehttp.Column[query.PayableRow] {
	type row = query.PayableRow
	text := func(key, label string, priority int, value func(row) string) tablehttp.Column[row] {
		return exportColumn(key, label, tablehttp.KindText, priority, func(v row) tablehttp.Cell { return tablehttp.Text(value(v)) })
	}
	money := func(key, label string, priority int, value func(row) int64) tablehttp.Column[row] {
		return exportColumn(key, label, tablehttp.KindMoney, priority, func(v row) tablehttp.Cell { return tablehttp.Money(value(v)) })
	}
	return []tablehttp.Column[row]{
		text("kind", "Kind", 3, func(v row) string {
			if v.Kind == query.PayableOpeningBill {
				return "Opening bill"
			}
			return "Bill"
		}),
		text("supplier", "Supplier", 1, func(v row) string { return v.SupplierName }),
		text("number", "Bill number", 2, func(v row) string {
			if v.Kind == query.PayableOpeningBill {
				return ""
			}
			return number(docnumber.KindBill, v.Number)
		}),
		text("invoice_number", "Supplier invoice", 1, func(v row) string { return v.InvoiceNo }),
		exportColumn("bill_date", "Bill date", tablehttp.KindDate, 3, func(v row) tablehttp.Cell { return tablehttp.Date(v.BillDate) }),
		exportColumn("due_on", "Due on", tablehttp.KindDate, 1, func(v row) tablehttp.Cell { return tablehttp.Date(v.DueOn) }),
		exportColumn("days_overdue", "Days overdue", tablehttp.KindQuantity, 2, func(v row) tablehttp.Cell { return tablehttp.Quantity(int64(max(v.DaysPastDue, 0))) }),
		text("bucket", "Ageing", 2, func(v row) string { return ageingBucketLabel(v.DaysPastDue) }),
		summed(money("total", "Total", 2, func(v row) int64 { return v.TotalPaise })),
		summed(money("outstanding", "Outstanding", 1, func(v row) int64 { return v.OutstandingPaise })),
		money("supplier_credit", "Supplier credit", 3, func(v row) int64 { return v.SupplierCreditPaise }),
	}
}

func supplierExportColumns(int) []tablehttp.Column[query.SupplierRow] {
	type row = query.SupplierRow
	return []tablehttp.Column[row]{
		textCol("name", "Supplier", 1, func(v row) string { return v.Name }),
		textCol("kind", "Kind", 2, func(v row) string { return v.Kind }),
		textCol("gstin", "GSTIN", 1, func(v row) string { return v.GSTIN }),
		textCol("state_code", "State code", 3, func(v row) string { return v.StateCode }),
		textCol("phone", "Phone", 2, func(v row) string { return v.Phone }),
		exportColumn("payment_terms_days", "Payment terms (days)", tablehttp.KindQuantity, 3, func(v row) tablehttp.Cell { return tablehttp.Quantity(int64(v.PaymentTermsDays)) }),
		textCol("msme_category", "MSME category", 3, func(v row) string { return v.MSMECategory }),
		exportColumn("active", "Active", tablehttp.KindFlag, 2, func(v row) tablehttp.Cell { return yesNo(v.Active) }),
		textCol("missing_fields", "Missing", 3, func(v row) string { return strings.Join(v.MissingFields, ", ") }),
	}
}

func purchaseOrderExportColumns(int) []tablehttp.Column[query.OrderRow] {
	type row = query.OrderRow
	return []tablehttp.Column[row]{
		textCol("number", "Order number", 1, func(v row) string { return number(docnumber.KindPurchaseOrder, v.Number) }),
		exportColumn("date", "Order date", tablehttp.KindDate, 2, func(v row) tablehttp.Cell { return tablehttp.Date(company.BusinessDay(v.CreatedAt)) }),
		textCol("supplier", "Supplier", 1, func(v row) string { return v.SupplierName }),
		textCol("state", "State", 2, func(v row) string { return v.State }),
		exportColumn("expected_on", "Expected on", tablehttp.KindDate, 3, func(v row) tablehttp.Cell { return tablehttp.Date(dayOrZero(v.ExpectedOn)) }),
		moneyCol("total", "Total", 1, func(v row) int64 { return v.TotalPaise }),
	}
}

func goodsReceiptExportColumns(int) []tablehttp.Column[query.ReceiptRow] {
	type row = query.ReceiptRow
	return []tablehttp.Column[row]{
		textCol("number", "Receipt number", 1, func(v row) string { return number(docnumber.KindGoodsReceipt, v.Number) }),
		exportColumn("received_on", "Received on", tablehttp.KindDate, 1, func(v row) tablehttp.Cell { return tablehttp.Date(v.ReceivedOn) }),
		textCol("supplier", "Supplier", 1, func(v row) string { return v.SupplierName }),
		textCol("supplier_ref", "Supplier reference", 2, func(v row) string { return v.SupplierRef }),
		textCol("billing", "Billing", 2, func(v row) string { return v.Billing }),
		textCol("status", "Status", 2, func(v row) string { return v.Status }),
	}
}

func billExportColumns(int) []tablehttp.Column[query.BillRow] {
	type row = query.BillRow
	return []tablehttp.Column[row]{
		textCol("number", "Bill number", 2, func(v row) string { return number(docnumber.KindBill, v.Number) }),
		textCol("invoice_number", "Supplier invoice", 1, func(v row) string { return v.InvoiceNo }),
		textCol("supplier", "Supplier", 1, func(v row) string { return v.SupplierName }),
		exportColumn("bill_date", "Bill date", tablehttp.KindDate, 2, func(v row) tablehttp.Cell { return tablehttp.Date(v.BillDate) }),
		exportColumn("due_on", "Due on", tablehttp.KindDate, 2, func(v row) tablehttp.Cell { return tablehttp.Date(v.DueOn) }),
		textCol("review", "Review", 3, func(v row) string { return v.Review }),
		textCol("status", "Status", 2, func(v row) string { return v.Status }),
		moneyCol("total", "Total", 1, func(v row) int64 { return v.TotalPaise }),
		moneyCol("outstanding", "Outstanding", 1, func(v row) int64 { return v.OutstandingPaise }),
	}
}

func debitNoteExportColumns(int) []tablehttp.Column[query.DebitNoteRow] {
	type row = query.DebitNoteRow
	return []tablehttp.Column[row]{
		textCol("number", "Debit note number", 1, func(v row) string { return number(docnumber.KindDebitNote, v.Number) }),
		exportColumn("date", "Date", tablehttp.KindDate, 2, func(v row) tablehttp.Cell { return tablehttp.Date(company.BusinessDay(v.CreatedAt)) }),
		textCol("supplier", "Supplier", 1, func(v row) string { return v.SupplierName }),
		textCol("reason", "Reason", 2, func(v row) string { return v.Reason }),
		textCol("supplier_credit_ref", "Supplier credit note", 2, func(v row) string { return v.SupplierCreditRef }),
		textCol("status", "Status", 2, func(v row) string { return v.Status }),
		moneyCol("amount", "Amount", 1, func(v row) int64 { return v.AmountPaise }),
	}
}

func materialExportColumns(int) []tablehttp.Column[query.MaterialRow] {
	type row = query.MaterialRow
	return []tablehttp.Column[row]{
		textCol("name", "Material", 1, func(v row) string { return v.Name }),
		textCol("unit", "Unit", 2, func(v row) string { return v.Unit }),
		textCol("hsn", "HSN", 2, func(v row) string { return v.HSN }),
		exportColumn("gst_rate", "GST rate", tablehttp.KindRate, 2, func(v row) tablehttp.Cell { return tablehttp.Rate(v.GSTRateBps) }),
		exportColumn("reorder_level", "Reorder level", tablehttp.KindQuantity, 3, func(v row) tablehttp.Cell { return tablehttp.Quantity(v.ReorderLevel) }),
		exportColumn("on_hand", "On hand", tablehttp.KindQuantity, 1, func(v row) tablehttp.Cell { return tablehttp.Quantity(v.OnHand) }),
		exportColumn("active", "Active", tablehttp.KindFlag, 3, func(v row) tablehttp.Cell { return yesNo(v.Active) }),
	}
}

func supplierPaymentExportColumns(int) []tablehttp.Column[query.PaymentRow] {
	type row = query.PaymentRow
	return []tablehttp.Column[row]{
		textCol("number", "Payment number", 1, func(v row) string { return number(docnumber.KindPayment, v.Number) }),
		exportColumn("paid_on", "Paid on", tablehttp.KindDate, 1, func(v row) tablehttp.Cell { return tablehttp.Date(v.PaidOn) }),
		textCol("supplier", "Supplier", 1, func(v row) string { return v.SupplierName }),
		textCol("method", "Method", 2, func(v row) string { return v.Method }),
		textCol("reference", "Reference", 2, func(v row) string { return v.Reference }),
		moneyCol("amount", "Amount", 1, func(v row) int64 { return v.AmountPaise }),
		moneyCol("on_account", "On account", 3, func(v row) int64 { return v.OnAccountPaise }),
		exportColumn("cancelled", "Cancelled", tablehttp.KindFlag, 2, func(v row) tablehttp.Cell { return yesNo(v.CancelledAt != nil) }),
	}
}

func challanExportColumns(int) []tablehttp.Column[query.ChallanRow] {
	type row = query.ChallanRow
	return []tablehttp.Column[row]{
		textCol("number", "Challan number", 1, func(v row) string { return number(docnumber.KindJobWork, v.Number) }),
		exportColumn("challan_date", "Challan date", tablehttp.KindDate, 2, func(v row) tablehttp.Cell { return tablehttp.Date(v.ChallanDate) }),
		textCol("job_worker", "Job worker", 1, func(v row) string { return v.JobWorkerName }),
		textCol("state", "State", 2, func(v row) string { return v.State }),
		moneyCol("value", "Value", 1, func(v row) int64 { return v.ValuePaise }),
	}
}

func dayOrZero(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}
