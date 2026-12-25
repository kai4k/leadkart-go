package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// InvoiceIssuedV1 signals an order's tax invoice was issued (plan 2 Task 3). The issue is an order transaction (the
// order's lock only, owner 2026-12-15: one aggregate per transaction); the invoice's receivable, what the customer owes,
// is opened by this event in a money transaction under the customer's money lock (the open invoice receivable
// subscriber). Between the two, the customer's exposure still counts the order as unbilled. The issuer is an author
// pair: the member, or the LeadKart operator's person inside the company's operator scope (exactly one is set).
// TenantScoped. Orders opens the receivable; Dispatch records the number and the e-way value on the order's note.
type InvoiceIssuedV1 struct {
	TenantIDClaim            uuid.UUID `json:"tenant_id"`
	InvoiceID                string    `json:"invoice_id"`
	OrderID                  string    `json:"order_id"`
	CustomerLeadID           string    `json:"customer_lead_id"`
	Number                   string    `json:"number"`
	GrandTotalPaise          int64     `json:"grand_total_paise"`
	IssuedAtUTC              time.Time `json:"issued_at_utc"`
	IssuedByMembershipID     string    `json:"issued_by_membership_id,omitzero"`
	IssuedByOperatorPersonID string    `json:"issued_by_operator_person_id,omitzero"`
	EwayValuePaise           int64     `json:"eway_value_paise,omitzero"`
	// TaxablePaise is the value before tax.
	TaxablePaise int64 `json:"taxable_paise,omitzero"`
}

// TopicInvoiceIssuedV1 is the canonical wire alias.
const TopicInvoiceIssuedV1 = "orders.invoice_issued.v1"

// Topic returns the canonical wire alias.
func (InvoiceIssuedV1) Topic() string { return TopicInvoiceIssuedV1 }

// OccurredAt returns the domain timestamp.
func (e InvoiceIssuedV1) OccurredAt() time.Time { return e.IssuedAtUTC }

// TenantID satisfies [TenantScoped].
func (e InvoiceIssuedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = InvoiceIssuedV1{}
	_              = register(InvoiceIssuedV1{})
)
