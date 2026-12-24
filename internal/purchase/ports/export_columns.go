package ports

import (
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/purchase/app/query"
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
