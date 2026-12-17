// Package tokenanswer owns the order's answer to a token receipt (the token saga, ADR 0086): a receipt earmarked to an
// order is accepted as its token or refused with a reason, once. The order's transaction records the answer beside its
// decision, keyed by the receipt, so a redelivered receipt gets the answer it got the first time, never a new decision
// taken on whatever state the order has reached since (a refused receipt is never accepted later, a cheque token's
// bounce notwithstanding). An answer is written once and never changed or deleted.
package tokenanswer

import (
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
)

// ErrInvalid is the sentinel for constructor invariant violations.
var ErrInvalid = errors.New("tokenanswer: invalid")

// ID is the receipt the answer is to (one answer per receipt).
type ID string

// String returns the UUID string.
func (i ID) String() string { return string(i) }

// Outcome is what the order answered.
type Outcome string

// The closed set; they match the CHECK of orders.order_token_answers.outcome.
const (
	Accepted Outcome = "accepted"
	Refused  Outcome = "refused"
)

// Reason is why the order refused a token receipt.
type Reason string

// The closed set; they match the CHECK of orders.order_token_answers.reason (and are the receipt's release reasons).
const (
	ReasonOrderCancelled        Reason = "order_cancelled"
	ReasonTokenAlreadyRecorded  Reason = "token_already_recorded"
	ReasonOrderNotAwaitingToken Reason = "order_not_awaiting_token"
)

// IsValid reports whether r is in the closed set.
func (r Reason) IsValid() bool {
	return r == ReasonOrderCancelled || r == ReasonTokenAlreadyRecorded || r == ReasonOrderNotAwaitingToken
}

// Answer is the order's answer to one token receipt.
type Answer struct {
	receiptID  ID
	tenantID   tenant.ID
	orderID    string
	outcome    Outcome
	reason     Reason
	answeredAt time.Time
	by         membership.ID
}

// NewInput is the input of [New].
type NewInput struct {
	TenantID  tenant.ID
	OrderID   string
	ReceiptID ID
	Outcome   Outcome
	// Reason is the refusal's, one of the closed set; "" for an acceptance.
	Reason Reason
	// By is the member who recorded the receipt: the actor the order answered for.
	By membership.ID
	At time.Time
}

// New is the order's answer: accepted with no reason, or refused with one of the closed set; anything else, a missing
// id, member or time is [ErrInvalid]. The time is kept to the microsecond, as stored, so a redelivered answer is the
// same answer.
func New(in NewInput) (*Answer, error) {
	switch {
	case in.Outcome == Accepted && in.Reason != "":
		return nil, fmt.Errorf("%w: an acceptance has no reason", ErrInvalid)
	case in.Outcome == Refused && !in.Reason.IsValid():
		return nil, fmt.Errorf("%w: refusal reason %q", ErrInvalid, in.Reason)
	case in.Outcome != Accepted && in.Outcome != Refused:
		return nil, fmt.Errorf("%w: outcome %q", ErrInvalid, in.Outcome)
	}
	for _, f := range [...]struct{ name, v string }{
		{"tenant_id", in.TenantID.String()}, {"order_id", in.OrderID}, {"receipt_id", in.ReceiptID.String()}, {"by", in.By.String()},
	} {
		if err := fieldcheck.UUID(ErrInvalid, f.name, f.v); err != nil {
			return nil, err
		}
	}
	if in.At.IsZero() {
		return nil, fmt.Errorf("%w: answered_at required", ErrInvalid)
	}
	return &Answer{receiptID: in.ReceiptID, tenantID: in.TenantID, orderID: in.OrderID, outcome: in.Outcome, reason: in.Reason,
		answeredAt: in.At.UTC().Truncate(time.Microsecond), by: in.By}, nil
}

// Snapshot is the persistence DTO consumed by [UnmarshalFromDB].
type Snapshot struct {
	ReceiptID  ID
	TenantID   tenant.ID
	OrderID    string
	Outcome    Outcome
	Reason     Reason
	AnsweredAt time.Time
	By         membership.ID
}

// UnmarshalFromDB rehydrates without validating.
func UnmarshalFromDB(s Snapshot) *Answer {
	return &Answer{receiptID: s.ReceiptID, tenantID: s.TenantID, orderID: s.OrderID, outcome: s.Outcome, reason: s.Reason, answeredAt: s.AnsweredAt,
		by: s.By}
}

// ReceiptID returns the receipt answered.
func (a *Answer) ReceiptID() ID { return a.receiptID }

// TenantID returns the company.
func (a *Answer) TenantID() tenant.ID { return a.tenantID }

// OrderID returns the order that answered.
func (a *Answer) OrderID() string { return a.orderID }

// Outcome returns accepted or refused.
func (a *Answer) Outcome() Outcome { return a.outcome }

// Reason returns why it was refused, or "".
func (a *Answer) Reason() Reason { return a.reason }

// AnsweredAt returns when the order answered.
func (a *Answer) AnsweredAt() time.Time { return a.answeredAt }

// By returns the member who recorded the receipt (the actor the order answered for).
func (a *Answer) By() membership.ID { return a.by }
