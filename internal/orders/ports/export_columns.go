package ports

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// orderStateLabels are the words the web shows for an order's state.
var orderStateLabels = map[order.State]string{
	order.StateQuotationDraft: "Quote draft", order.StateQuotationApproved: "Quote approved",
	order.StateTokenPaid: "Advance paid", order.StateConfirmed: "Confirmed", order.StatePacked: "Packed",
	order.StateInvoiced: "Invoiced", order.StateDispatching: "Dispatching", order.StateDispatched: "Dispatched",
	order.StateDelivered: "Delivered", order.StateComplete: "Complete", order.StateCancelled: "Cancelled",
}

// exportColumn is one column of a list's file.
func exportColumn[T any](key, label string, kind tablehttp.Kind, priority int, value func(T) tablehttp.Cell) tablehttp.Column[T] { // arch-test:bare-any-generic — T is a list's row view; it is only handed to value.
	return tablehttp.Column[T]{
		ColumnMeta: tablehttp.ColumnMeta{Key: key, Label: label, Kind: kind, Priority: priority},
		Value:      value,
	}
}

// businessDate is the company's calendar day of an instant; the zero instant stays an empty cell.
func businessDate(at time.Time, offsetMinutes int) tablehttp.Cell {
	if at.IsZero() {
		return tablehttp.Empty(tablehttp.KindDate)
	}
	return tablehttp.Date(expiry.BusinessDay(at, offsetMinutes))
}

func orderExportColumns(offsetMinutes int) []tablehttp.Column[query.OrderView] {
	type row = query.OrderView
	return []tablehttp.Column[row]{
		exportColumn("number", "Number", tablehttp.KindText, 1, func(v row) tablehttp.Cell { return tablehttp.Text(v.NumberDisplay) }),
		exportColumn("placed_on", "Placed on", tablehttp.KindDate, 2, func(v row) tablehttp.Cell { return businessDate(v.CreatedAt, offsetMinutes) }),
		exportColumn("customer", "Customer", tablehttp.KindText, 1, func(v row) tablehttp.Cell { return tablehttp.Text(v.CustomerName) }),
		exportColumn("status", "Status", tablehttp.KindText, 2, func(v row) tablehttp.Cell { return tablehttp.Text(orderStateLabels[order.State(v.State)]) }),
		exportColumn("items", "Items", tablehttp.KindQuantity, 3, func(v row) tablehttp.Cell { return tablehttp.Quantity(int64(len(v.Items))) }),
		exportColumn("total", "Total", tablehttp.KindMoney, 1, func(v row) tablehttp.Cell { return tablehttp.Money(v.GrandTotalPaise) }),
	}
}

func receivableExportColumns(offsetMinutes int) []tablehttp.Column[query.ReceivableView] {
	type row = query.ReceivableView
	return []tablehttp.Column[row]{
		exportColumn("invoice_number", "Invoice number", tablehttp.KindText, 1, func(v row) tablehttp.Cell { return tablehttp.Text(v.InvoiceNumber) }),
		exportColumn("invoice_date", "Invoice date", tablehttp.KindDate, 3, func(v row) tablehttp.Cell { return businessDate(v.IssuedAt, offsetMinutes) }),
		exportColumn("customer", "Customer", tablehttp.KindText, 1, func(v row) tablehttp.Cell { return tablehttp.Text(v.CustomerName) }),
		exportColumn("due_on", "Due on", tablehttp.KindDate, 2, func(v row) tablehttp.Cell { return tablehttp.Date(v.DueOn) }),
		exportColumn("days_overdue", "Days overdue", tablehttp.KindQuantity, 2, func(v row) tablehttp.Cell { return tablehttp.Quantity(int64(v.DaysPastDue)) }),
		exportColumn("total", "Total", tablehttp.KindMoney, 2, func(v row) tablehttp.Cell { return tablehttp.Money(v.BilledPaise) }),
		exportColumn("paid", "Received", tablehttp.KindMoney, 3, func(v row) tablehttp.Cell { return tablehttp.Money(v.ReceivedPaise) }),
		exportColumn("outstanding", "Outstanding", tablehttp.KindMoney, 1, func(v row) tablehttp.Cell { return tablehttp.Money(v.OutstandingPaise) }),
		exportColumn("last_reminder", "Last reminder", tablehttp.KindDate, 3, func(v row) tablehttp.Cell {
			if v.LastRemindedAt == nil {
				return tablehttp.Empty(tablehttp.KindDate)
			}
			return businessDate(*v.LastRemindedAt, offsetMinutes)
		}),
	}
}

func customerAccountExportColumns(int) []tablehttp.Column[query.CustomerAccountRow] {
	type row = query.CustomerAccountRow
	return []tablehttp.Column[row]{
		exportColumn("customer", "Customer", tablehttp.KindText, 1, func(v row) tablehttp.Cell { return tablehttp.Text(v.CustomerName) }),
		exportColumn("credit_limit", "Credit limit", tablehttp.KindMoney, 2, func(v row) tablehttp.Cell {
			// no limit, as the web shows it
			if v.EffectiveLimitPaise <= 0 {
				return tablehttp.Empty(tablehttp.KindMoney)
			}
			return tablehttp.Money(v.EffectiveLimitPaise)
		}),
		exportColumn("terms_days", "Terms (days)", tablehttp.KindQuantity, 3, func(v row) tablehttp.Cell { return tablehttp.Quantity(int64(v.EffectiveTermsDays)) }),
		exportColumn("on_hold", "On hold", tablehttp.KindFlag, 2, func(v row) tablehttp.Cell { return tablehttp.Flag(v.Hold == string(customeraccount.HoldOn)) }),
		exportColumn("outstanding", "Outstanding", tablehttp.KindMoney, 1, func(v row) tablehttp.Cell { return tablehttp.Money(v.OutstandingPaise) }),
		exportColumn("overdue", "Overdue", tablehttp.KindMoney, 1, func(v row) tablehttp.Cell { return tablehttp.Money(v.OverduePaise) }),
		exportColumn("credit_to_apply", "Credit to apply", tablehttp.KindMoney, 3, func(v row) tablehttp.Cell { return tablehttp.Money(v.CreditToApplyPaise) }),
	}
}

// invoiceStatusLabels are the words the web shows for where an invoice's money stands.
var invoiceStatusLabels = map[query.InvoiceStatus]string{
	query.InvoiceOpen: "Open", query.InvoiceOverdue: "Overdue", query.InvoicePaid: "Paid", query.InvoiceCancelled: "Cancelled",
}

func invoiceExportColumns(offsetMinutes int) []tablehttp.Column[query.InvoiceRowView] {
	type row = query.InvoiceRowView
	money := func(key, label string, priority int, paise func(row) int64) tablehttp.Column[row] {
		return exportColumn(key, label, tablehttp.KindMoney, priority, func(v row) tablehttp.Cell { return tablehttp.Money(paise(v)) })
	}
	return []tablehttp.Column[row]{
		exportColumn("number", "Number", tablehttp.KindText, 1, func(v row) tablehttp.Cell { return tablehttp.Text(v.Number) }),
		exportColumn("invoice_date", "Invoice date", tablehttp.KindDate, 2, func(v row) tablehttp.Cell { return businessDate(v.IssuedAt, offsetMinutes) }),
		exportColumn("customer", "Customer", tablehttp.KindText, 1, func(v row) tablehttp.Cell { return tablehttp.Text(v.CustomerName) }),
		exportColumn("gstin", "Customer GSTIN", tablehttp.KindText, 2, func(v row) tablehttp.Cell { return tablehttp.Text(v.BuyerGSTIN) }),
		exportColumn("place_of_supply", "Place of supply", tablehttp.KindText, 3, func(v row) tablehttp.Cell { return tablehttp.Text(v.PlaceOfSupply) }),
		money("taxable", "Taxable value", 2, func(v row) int64 { return v.TaxablePaise }),
		money("cgst", "CGST", 3, func(v row) int64 { return v.CGSTPaise }),
		money("sgst", "SGST", 3, func(v row) int64 { return v.SGSTPaise }),
		money("igst", "IGST", 3, func(v row) int64 { return v.IGSTPaise }),
		money("round_off", "Round off", 3, func(v row) int64 { return v.RoundOffPaise }),
		money("total", "Total", 1, func(v row) int64 { return v.GrandTotalPaise }),
		exportColumn("due_on", "Due on", tablehttp.KindDate, 2, func(v row) tablehttp.Cell { return tablehttp.Date(v.DueOn) }),
		money("outstanding", "Outstanding", 1, func(v row) int64 { return v.OutstandingPaise }),
		exportColumn("status", "Status", tablehttp.KindText, 2, func(v row) tablehttp.Cell { return tablehttp.Text(invoiceStatusLabels[v.Status]) }),
	}
}
