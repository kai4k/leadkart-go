package ports

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/tablehttp"
	"github.com/leadkart/leadkart-go/internal/orders/app/query"
	"github.com/leadkart/leadkart-go/internal/orders/domain/cheque"
	"github.com/leadkart/leadkart-go/internal/orders/domain/customeraccount"
	"github.com/leadkart/leadkart-go/internal/orders/domain/depositslip"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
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

var quotationStateLabels = map[quotation.State]string{quotation.StateDraft: "Draft", quotation.StateApproved: "Approved", quotation.StateRejected: "Rejected"}

var chequeStateLabels = map[cheque.State]string{
	cheque.StateInHand: "In hand", cheque.StateDeposited: "Deposited", cheque.StateCleared: "Cleared",
	cheque.StateBounced: "Bounced", cheque.StateReturned: "Returned", cheque.StateSettled: "Settled",
}

var depositSlipStateLabels = map[depositslip.State]string{depositslip.StateDraft: "Draft", depositslip.StateDeposited: "Deposited"}

var receiptMethodLabels = map[string]string{
	"upi": "UPI", "neft": "NEFT", "rtgs": "RTGS", "imps": "IMPS", "cash": "Cash", "card_offline": "Card", "order_transfer": "Order transfer",
}

var earmarkLabels = map[receipt.Earmark]string{
	receipt.EarmarkPending: "Pending", receipt.EarmarkHeld: "Held", receipt.EarmarkApplied: "Applied", receipt.EarmarkReleased: "Released",
}

// optionalDate is a date that may not have happened yet.
func optionalDate(at *time.Time) tablehttp.Cell {
	if at == nil || at.IsZero() {
		return tablehttp.Empty(tablehttp.KindDate)
	}
	return tablehttp.Date(*at)
}

func quotationExportColumns(offsetMinutes int) []tablehttp.Column[query.QuotationView] {
	type row = query.QuotationView
	return []tablehttp.Column[row]{
		exportColumn("number", "Number", tablehttp.KindText, 1, func(v row) tablehttp.Cell { return tablehttp.Text(v.NumberDisplay) }),
		exportColumn("made_on", "Made on", tablehttp.KindDate, 2, func(v row) tablehttp.Cell { return businessDate(v.CreatedAt, offsetMinutes) }),
		exportColumn("customer", "Customer", tablehttp.KindText, 1, func(v row) tablehttp.Cell { return tablehttp.Text(v.CustomerName) }),
		exportColumn("status", "Status", tablehttp.KindText, 2, func(v row) tablehttp.Cell { return tablehttp.Text(quotationStateLabels[quotation.State(v.State)]) }),
		exportColumn("revision", "Revision", tablehttp.KindQuantity, 3, func(v row) tablehttp.Cell { return tablehttp.Quantity(v.RevisionNumber) }),
		exportColumn("items", "Items", tablehttp.KindQuantity, 3, func(v row) tablehttp.Cell { return tablehttp.Quantity(int64(len(v.Items))) }),
		exportColumn("subtotal", "Subtotal", tablehttp.KindMoney, 3, func(v row) tablehttp.Cell { return tablehttp.Money(v.SubtotalPaise) }),
		exportColumn("tax", "Tax", tablehttp.KindMoney, 3, func(v row) tablehttp.Cell { return tablehttp.Money(v.TaxPaise) }),
		exportColumn("total", "Total", tablehttp.KindMoney, 1, func(v row) tablehttp.Cell { return tablehttp.Money(v.GrandTotalPaise) }),
	}
}

func chequeExportColumns(int) []tablehttp.Column[query.ChequeView] {
	type row = query.ChequeView
	return []tablehttp.Column[row]{
		exportColumn("number", "Cheque number", tablehttp.KindText, 1, func(v row) tablehttp.Cell { return tablehttp.Text(v.Cheque.Number()) }),
		exportColumn("customer", "Customer", tablehttp.KindText, 1, func(v row) tablehttp.Cell { return tablehttp.Text(v.CustomerName) }),
		exportColumn("bank", "Bank", tablehttp.KindText, 2, func(v row) tablehttp.Cell { return tablehttp.Text(v.Cheque.DraweeBank()) }),
		exportColumn("drawer", "Drawer", tablehttp.KindText, 3, func(v row) tablehttp.Cell { return tablehttp.Text(v.Cheque.DrawerName()) }),
		exportColumn("amount", "Amount", tablehttp.KindMoney, 1, func(v row) tablehttp.Cell { return tablehttp.Money(v.Cheque.AmountPaise()) }),
		exportColumn("cheque_date", "Cheque date", tablehttp.KindDate, 2, func(v row) tablehttp.Cell { return tablehttp.Date(v.Cheque.ChequeDate()) }),
		exportColumn("received_on", "Received on", tablehttp.KindDate, 3, func(v row) tablehttp.Cell { return tablehttp.Date(v.Cheque.ReceivedOn()) }),
		exportColumn("status", "Status", tablehttp.KindText, 2, func(v row) tablehttp.Cell { return tablehttp.Text(chequeStateLabels[v.Cheque.State()]) }),
		exportColumn("deposited_on", "Deposited on", tablehttp.KindDate, 3, func(v row) tablehttp.Cell { return optionalDate(v.Cheque.DepositedOn()) }),
		exportColumn("cleared_on", "Cleared on", tablehttp.KindDate, 3, func(v row) tablehttp.Cell { return optionalDate(v.Cheque.ClearedOn()) }),
		exportColumn("bounced_on", "Bounced on", tablehttp.KindDate, 3, func(v row) tablehttp.Cell { return optionalDate(v.Cheque.BouncedOn()) }),
	}
}

func depositSlipExportColumns(offsetMinutes int) []tablehttp.Column[query.DepositSlipView] {
	type row = query.DepositSlipView
	return []tablehttp.Column[row]{
		exportColumn("number", "Number", tablehttp.KindText, 1, func(v row) tablehttp.Cell { return tablehttp.Text(v.NumberDisplay) }),
		exportColumn("made_on", "Made on", tablehttp.KindDate, 2, func(v row) tablehttp.Cell { return businessDate(v.CreatedAt, offsetMinutes) }),
		exportColumn("bank_account", "Bank account", tablehttp.KindText, 1, func(v row) tablehttp.Cell { return tablehttp.Text(v.BankLabel) }),
		exportColumn("status", "Status", tablehttp.KindText, 2, func(v row) tablehttp.Cell { return tablehttp.Text(depositSlipStateLabels[depositslip.State(v.State)]) }),
		exportColumn("deposit_on", "Deposited on", tablehttp.KindDate, 2, func(v row) tablehttp.Cell { return optionalDate(v.DepositOn) }),
		exportColumn("cheques", "Cheques", tablehttp.KindQuantity, 2, func(v row) tablehttp.Cell { return tablehttp.Quantity(int64(v.ChequeCount)) }),
		exportColumn("total", "Total", tablehttp.KindMoney, 1, func(v row) tablehttp.Cell { return tablehttp.Money(v.TotalPaise) }),
	}
}

func receiptExportColumns(int) []tablehttp.Column[query.ReceiptRowView] {
	type row = query.ReceiptRowView
	return []tablehttp.Column[row]{
		exportColumn("number", "Number", tablehttp.KindText, 1, func(v row) tablehttp.Cell { return tablehttp.Text(v.Number) }),
		exportColumn("received_on", "Received on", tablehttp.KindDate, 2, func(v row) tablehttp.Cell { return tablehttp.Date(v.ReceivedOn) }),
		exportColumn("customer", "Customer", tablehttp.KindText, 1, func(v row) tablehttp.Cell { return tablehttp.Text(v.CustomerName) }),
		exportColumn("method", "Method", tablehttp.KindText, 2, func(v row) tablehttp.Cell { return tablehttp.Text(receiptMethodLabels[v.Method]) }),
		exportColumn("reference", "Reference", tablehttp.KindText, 3, func(v row) tablehttp.Cell { return tablehttp.Text(v.Reference) }),
		exportColumn("amount", "Amount", tablehttp.KindMoney, 1, func(v row) tablehttp.Cell { return tablehttp.Money(v.AmountPaise) }),
		exportColumn("on_account", "On account", tablehttp.KindMoney, 2, func(v row) tablehttp.Cell { return tablehttp.Money(v.OnAccountPaise) }),
		exportColumn("refunded", "Refunded", tablehttp.KindMoney, 3, func(v row) tablehttp.Cell { return tablehttp.Money(v.RefundedPaise) }),
		exportColumn("order_number", "For order", tablehttp.KindText, 3, func(v row) tablehttp.Cell { return tablehttp.Text(v.OrderNumber) }),
		exportColumn("status", "Status", tablehttp.KindText, 2, func(v row) tablehttp.Cell {
			if v.CancelledAt != nil {
				return tablehttp.Text("Cancelled")
			}
			return tablehttp.Text(earmarkLabels[receipt.Earmark(v.Earmark)])
		}),
	}
}
