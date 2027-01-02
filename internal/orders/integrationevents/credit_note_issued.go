package integrationevents

import (
	"time"

	"github.com/google/uuid"
)

// CreditNoteIssuedV1 signals a note of credit (credit_note or cancellation_note) was issued against an invoice or an opening bill, in the
// transaction that wrote it. The issuer is an author pair: the member, or the LeadKart operator's person (exactly one is
// set). TenantScoped.
type CreditNoteIssuedV1 struct {
	TenantIDClaim uuid.UUID `json:"tenant_id"`
	CreditNoteID  string    `json:"credit_note_id"`
	// InvoiceID and OrderID are optional on the wire: a note against an opening bill has neither.
	InvoiceID                string                 `json:"invoice_id,omitzero"`
	OrderID                  string                 `json:"order_id,omitzero"`
	CustomerLeadID           string                 `json:"customer_lead_id"`
	Kind                     string                 `json:"kind"`
	Number                   string                 `json:"number"`
	AmountPaise              int64                  `json:"amount_paise"`
	TaxableValuePaise        int64                  `json:"taxable_value_paise"`
	CGSTPaise                int64                  `json:"cgst_paise"`
	SGSTPaise                int64                  `json:"sgst_paise"`
	IGSTPaise                int64                  `json:"igst_paise"`
	RoundOffPaise            int64                  `json:"round_off_paise"`
	Lines                    []CreditNoteIssuedLine `json:"lines"`
	IssuedAtUTC              time.Time              `json:"issued_at_utc"`
	IssuedByMembershipID     string                 `json:"issued_by_membership_id,omitzero"`
	IssuedByOperatorPersonID string                 `json:"issued_by_operator_person_id,omitzero"`
}

// CreditNoteIssuedLine is one credited invoice line.
type CreditNoteIssuedLine struct {
	Line              int    `json:"line"`
	ProductID         string `json:"product_id"`
	HSNCode           string `json:"hsn_code"`
	GSTRateBps        int32  `json:"gst_rate_bps"`
	TaxableValuePaise int64  `json:"taxable_value_paise"`
}

// TopicCreditNoteIssuedV1 is the canonical wire alias.
const TopicCreditNoteIssuedV1 = "orders.credit_note_issued.v1"

// Topic returns the canonical wire alias.
func (CreditNoteIssuedV1) Topic() string { return TopicCreditNoteIssuedV1 }

// OccurredAt returns the domain timestamp.
func (e CreditNoteIssuedV1) OccurredAt() time.Time { return e.IssuedAtUTC }

// TenantID satisfies [TenantScoped].
func (e CreditNoteIssuedV1) TenantID() uuid.UUID { return e.TenantIDClaim }

var (
	_ TenantScoped = CreditNoteIssuedV1{}
	_              = register(CreditNoteIssuedV1{})
)
