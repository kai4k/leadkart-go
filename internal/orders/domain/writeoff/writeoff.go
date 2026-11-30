// Package writeoff owns the [WriteOff] document: an unpaid balance of an invoice the company stops
// asking for (a short payment, a round-off, a customer who has stopped paying). It is a non-GST
// settlement voucher (Tally: a journal to a "Bad debts" or "Kasar" ledger; NetSuite: a write-off
// transaction), never a tax credit note: GSTR-1 does not change, and the Sec 34 credit note stays the
// tax route for returns and billing errors. Append-only; numbered WO-0001 per company.
package writeoff

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// Sentinels: ErrInvalid maps to 422, ErrExceedsOutstanding to 422 exceeds_outstanding.
var (
	ErrInvalid            = errors.New("writeoff: invalid")
	ErrExceedsOutstanding = errors.New("writeoff: amount exceeds the outstanding balance")
)

// MinReasonChars and MaxReasonChars bound the reason (runes), matching the column CHECK. The minimum
// is the approval request's (approval.MinReasonChars): one write-off form, one rule, whether the
// amount posts at once or goes up for approval.
const (
	MinReasonChars = 10
	MaxReasonChars = 1000
)

// ID is a UUIDv7.
type ID string

// String returns the UUID.
func (id ID) String() string { return string(id) }

// WriteOff is one posted write-off.
type WriteOff struct {
	id                ID
	tenantID          tenant.ID
	orderID           string
	invoiceID         string
	numberSeq         int64
	amountPaise       int64
	reason            string
	approvalRequestID string // "" when it was within the poster's own limit
	issuedBy          membership.ID
	issuedAt          time.Time

	events []Event
}

// NewInput is the constructor input.
type NewInput struct {
	ID                ID
	TenantID          tenant.ID
	OrderID           string
	InvoiceID         string
	NumberSeq         int64
	AmountPaise       int64
	Reason            string
	ApprovalRequestID string
	IssuedBy          membership.ID
	IssuedAt          time.Time
}

// New posts a write-off. The caller has checked the amount against the outstanding balance under
// the order lock ([CheckWithinOutstanding]).
func New(in NewInput) (*WriteOff, error) {
	if in.ID == "" || in.TenantID == "" || in.OrderID == "" || in.InvoiceID == "" || in.IssuedBy == "" || in.IssuedAt.IsZero() {
		return nil, fmt.Errorf("%w: id, tenant, order, invoice, issued_by and issued_at required", ErrInvalid)
	}
	if in.NumberSeq <= 0 {
		return nil, fmt.Errorf("%w: number_seq required", ErrInvalid)
	}
	if in.AmountPaise <= 0 {
		return nil, fmt.Errorf("%w: amount_paise must be positive", ErrInvalid)
	}
	reason, err := CleanReason(in.Reason)
	if err != nil {
		return nil, err
	}
	w := &WriteOff{
		id: in.ID, tenantID: in.TenantID, orderID: in.OrderID, invoiceID: in.InvoiceID,
		numberSeq: in.NumberSeq, amountPaise: in.AmountPaise, reason: reason,
		approvalRequestID: in.ApprovalRequestID, issuedBy: in.IssuedBy, issuedAt: in.IssuedAt,
	}
	w.events = append(w.events, PostedEvent{
		WriteOffID: w.id, TenantID: w.tenantID, OrderID: w.orderID, InvoiceID: w.invoiceID,
		NumberSeq: w.numberSeq, AmountPaise: w.amountPaise, Reason: w.reason,
		ApprovalRequestID: w.approvalRequestID, IssuedBy: w.issuedBy, IssuedAt: w.issuedAt,
	})
	return w, nil
}

// CleanReason trims and checks a reason: [MinReasonChars]..[MaxReasonChars] runes, no NUL.
func CleanReason(raw string) (string, error) {
	reason := strings.TrimSpace(raw)
	if n := utf8.RuneCountInString(reason); n < MinReasonChars || n > MaxReasonChars {
		return "", fmt.Errorf("%w: reason must be %d..%d characters", ErrInvalid, MinReasonChars, MaxReasonChars)
	}
	if err := textlimit.NoNUL("reason", reason); err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return reason, nil
}

// MaxPerInvoice bounds the write-offs of one invoice (the order's list reads them in one page).
const MaxPerInvoice = 50

// ErrTooMany is a write-off past [MaxPerInvoice]. Map to 422.
var ErrTooMany = errors.New("writeoff: the invoice already carries the most write-offs allowed")

// CheckCount refuses a write-off when the invoice already carries [MaxPerInvoice] of them.
func CheckCount(existing int) error {
	if existing >= MaxPerInvoice {
		return fmt.Errorf("%w (%d)", ErrTooMany, MaxPerInvoice)
	}
	return nil
}

// CheckWithinOutstanding refuses an amount above what the invoice still owes.
func CheckWithinOutstanding(outstandingPaise, amountPaise int64) error {
	if amountPaise <= 0 {
		return fmt.Errorf("%w: amount_paise must be positive", ErrInvalid)
	}
	if amountPaise > outstandingPaise {
		return fmt.Errorf("%w: %d paise asked, %d outstanding", ErrExceedsOutstanding, amountPaise, outstandingPaise)
	}
	return nil
}

// Snapshot is the persistence DTO.
type Snapshot struct {
	ID                ID
	TenantID          tenant.ID
	OrderID           string
	InvoiceID         string
	NumberSeq         int64
	AmountPaise       int64
	Reason            string
	ApprovalRequestID string
	IssuedBy          membership.ID
	IssuedAt          time.Time
}

// UnmarshalFromDB rehydrates without validating.
func UnmarshalFromDB(s Snapshot) *WriteOff {
	return &WriteOff{
		id: s.ID, tenantID: s.TenantID, orderID: s.OrderID, invoiceID: s.InvoiceID, numberSeq: s.NumberSeq,
		amountPaise: s.AmountPaise, reason: s.Reason, approvalRequestID: s.ApprovalRequestID,
		issuedBy: s.IssuedBy, issuedAt: s.IssuedAt,
	}
}

// ID is the voucher's identity.
func (w *WriteOff) ID() ID { return w.id }

// TenantID is the owning company.
func (w *WriteOff) TenantID() tenant.ID { return w.tenantID }

// OrderID is the order whose balance it settles.
func (w *WriteOff) OrderID() string { return w.orderID }

// InvoiceID is the order's invoice.
func (w *WriteOff) InvoiceID() string { return w.invoiceID }

// NumberSeq is its place in the company's write-off series (WO-0001 is 1).
func (w *WriteOff) NumberSeq() int64 { return w.numberSeq }

// AmountPaise is the amount written off.
func (w *WriteOff) AmountPaise() int64 { return w.amountPaise }

// Reason is why.
func (w *WriteOff) Reason() string { return w.reason }

// ApprovalRequestID is the request it was approved on; "" when it was within the poster's limit.
func (w *WriteOff) ApprovalRequestID() string { return w.approvalRequestID }

// IssuedBy is who posted it (the approver, for an approved request).
func (w *WriteOff) IssuedBy() membership.ID { return w.issuedBy }

// IssuedAt is when it posted.
func (w *WriteOff) IssuedAt() time.Time { return w.issuedAt }

// PullEvents drains the recorded events.
func (w *WriteOff) PullEvents() []Event {
	out := w.events
	w.events = nil
	return out
}

// Event is the sealed marker of write-off events.
type Event interface{ isWriteOffEvent() }

// PostedEvent fires when a write-off posts.
type PostedEvent struct {
	WriteOffID        ID
	TenantID          tenant.ID
	OrderID           string
	InvoiceID         string
	NumberSeq         int64
	AmountPaise       int64
	Reason            string
	ApprovalRequestID string
	IssuedBy          membership.ID
	IssuedAt          time.Time
}

func (PostedEvent) isWriteOffEvent() {}
