package integrationevents

import "time"

// The receivable scan's events (design invoice-due-dates-design.md). Both TenantScoped. The scan
// raises one per receivable per tier crossed (due soon, due today, overdue, then every 7 days while
// overdue); Notifications tells accounts and the customer's lead owner. Dates are the business day
// (midnight UTC).

// InvoiceDueSoonV1 signals an open invoice is within the company's due-soon window, or falls due
// today (DaysToDue 0).
type InvoiceDueSoonV1 struct {
	InvoiceID        string    `json:"invoice_id"`
	OrderID          string    `json:"order_id"`
	TenantID         string    `json:"tenant_id"`
	CustomerLeadID   string    `json:"customer_lead_id"`
	InvoiceNumber    string    `json:"invoice_number"`
	DueOn            time.Time `json:"due_on"`
	DaysToDue        int       `json:"days_to_due"`
	OutstandingPaise int64     `json:"outstanding_paise"`
	ScannedAtUTC     time.Time `json:"scanned_at_utc"`
}

// TopicInvoiceDueSoonV1 is the canonical wire alias.
const TopicInvoiceDueSoonV1 = "orders.invoice_due_soon.v1"

// Topic returns the canonical wire alias.
func (InvoiceDueSoonV1) Topic() string { return TopicInvoiceDueSoonV1 }

// OccurredAt returns the domain timestamp.
func (e InvoiceDueSoonV1) OccurredAt() time.Time { return e.ScannedAtUTC }

// TenantIDString satisfies [TenantScoped].
func (e InvoiceDueSoonV1) TenantIDString() string { return e.TenantID }

// InvoiceOverdueV1 signals an open invoice is past its due date; it repeats every 7 days.
type InvoiceOverdueV1 struct {
	InvoiceID        string    `json:"invoice_id"`
	OrderID          string    `json:"order_id"`
	TenantID         string    `json:"tenant_id"`
	CustomerLeadID   string    `json:"customer_lead_id"`
	InvoiceNumber    string    `json:"invoice_number"`
	DueOn            time.Time `json:"due_on"`
	DaysPastDue      int       `json:"days_past_due"`
	OutstandingPaise int64     `json:"outstanding_paise"`
	ScannedAtUTC     time.Time `json:"scanned_at_utc"`
}

// TopicInvoiceOverdueV1 is the canonical wire alias.
const TopicInvoiceOverdueV1 = "orders.invoice_overdue.v1"

// Topic returns the canonical wire alias.
func (InvoiceOverdueV1) Topic() string { return TopicInvoiceOverdueV1 }

// OccurredAt returns the domain timestamp.
func (e InvoiceOverdueV1) OccurredAt() time.Time { return e.ScannedAtUTC }

// TenantIDString satisfies [TenantScoped].
func (e InvoiceOverdueV1) TenantIDString() string { return e.TenantID }

var (
	_ TenantScoped = InvoiceDueSoonV1{}
	_              = register(InvoiceDueSoonV1{})
	_ TenantScoped = InvoiceOverdueV1{}
	_              = register(InvoiceOverdueV1{})
)
