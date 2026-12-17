// Package receipteffect owns the decision ledger of a receipt cancel's order step (the receipt-cancel saga, ADR
// 0086): when a token receipt is cancelled, the person chose what its order does (back to quotation, keep, cancel it
// too, or nothing left to choose), and the order applies that choice in its own transaction, by the receipt's
// cancelled event. Every outcome is recorded once, keyed by the receipt: applied, or failed with why (the order moved
// on in the race window, or the money on it changed) and the order's state then. Nothing retries a failure and no
// other choice is made for the person: they see it and act on the order themselves. A redelivered event finds the
// outcome and does nothing. An outcome is written once and never changed or deleted.
package receipteffect

import (
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// ErrInvalid is the sentinel for constructor invariant violations.
var ErrInvalid = errors.New("receipteffect: invalid")

// ID is the cancelled receipt the outcome is of (one outcome per receipt).
type ID string

// String returns the UUID string.
func (i ID) String() string { return string(i) }

// Status is how the order's step ended.
type Status string

// The closed set; they match the CHECK of orders.receipt_order_effects.status.
const (
	Applied Status = "applied"
	Failed  Status = "failed"
)

// Reason is why the order's step failed.
type Reason string

// The closed set; they match the CHECK of orders.receipt_order_effects.reason.
const (
	// ReasonOrderMovedOn — the order moved past the state the choice was made for (e.g. invoiced) before its step ran.
	ReasonOrderMovedOn Reason = "order_moved_on"
	// ReasonMoneyChanged — cancel_order: the money on the order, or a cheque in hand for it, changed after the person
	// was asked about it (F3a).
	ReasonMoneyChanged Reason = "money_changed"
)

// IsValid reports whether r is in the closed set.
func (r Reason) IsValid() bool { return r == ReasonOrderMovedOn || r == ReasonMoneyChanged }

// Effect is the recorded outcome of one receipt cancel's order step.
type Effect struct {
	receiptID  ID
	tenantID   tenant.ID
	orderID    string
	status     Status
	reason     Reason
	orderState order.State
	occurredAt time.Time
	by         membership.ID
	// dismissal is the person's word on a failed notice, nil until dismissed.
	dismissal *Dismissal
}

// NewInput is the input of [New].
type NewInput struct {
	TenantID  tenant.ID
	ReceiptID ID
	OrderID   string
	Status    Status
	// Reason is the failure's, one of the closed set; "" for an applied step.
	Reason Reason
	// OrderState is the order's state once the step ran (a failed step leaves it as it found it).
	OrderState order.State
	// By is the membership the step moved the order with (the cancel's actor).
	By membership.ID
	At time.Time
}

// New is the outcome: applied with no reason, or failed with one of the closed set; anything else, a missing id,
// member or time, or an unknown order state is [ErrInvalid]. The time is kept to the microsecond, as stored.
func New(in NewInput) (*Effect, error) {
	switch {
	case in.Status == Applied && in.Reason != "":
		return nil, fmt.Errorf("%w: an applied step has no reason", ErrInvalid)
	case in.Status == Failed && !in.Reason.IsValid():
		return nil, fmt.Errorf("%w: failure reason %q", ErrInvalid, in.Reason)
	case in.Status != Applied && in.Status != Failed:
		return nil, fmt.Errorf("%w: status %q", ErrInvalid, in.Status)
	case !in.OrderState.IsValid():
		return nil, fmt.Errorf("%w: order state %q", ErrInvalid, in.OrderState)
	}
	for _, f := range [...]struct{ name, v string }{
		{"tenant_id", in.TenantID.String()}, {"receipt_id", in.ReceiptID.String()}, {"order_id", in.OrderID}, {"by", in.By.String()},
	} {
		if err := fieldcheck.UUID(ErrInvalid, f.name, f.v); err != nil {
			return nil, err
		}
	}
	if in.At.IsZero() {
		return nil, fmt.Errorf("%w: occurred_at required", ErrInvalid)
	}
	return &Effect{receiptID: in.ReceiptID, tenantID: in.TenantID, orderID: in.OrderID, status: in.Status, reason: in.Reason,
		orderState: in.OrderState, occurredAt: in.At.UTC().Truncate(time.Microsecond), by: in.By}, nil
}

// Snapshot is the persistence DTO consumed by [UnmarshalFromDB].
type Snapshot struct {
	ReceiptID  ID
	TenantID   tenant.ID
	OrderID    string
	Status     Status
	Reason     Reason
	OrderState order.State
	OccurredAt time.Time
	By         membership.ID
	// Dismissal is the notice's dismissal, nil when it has none.
	Dismissal *Dismissal
}

// UnmarshalFromDB rehydrates without validating.
func UnmarshalFromDB(s Snapshot) *Effect {
	return &Effect{receiptID: s.ReceiptID, tenantID: s.TenantID, orderID: s.OrderID, status: s.Status, reason: s.Reason,
		orderState: s.OrderState, occurredAt: s.OccurredAt, by: s.By, dismissal: s.Dismissal}
}

// ReceiptID returns the cancelled receipt.
func (e *Effect) ReceiptID() ID { return e.receiptID }

// TenantID returns the company.
func (e *Effect) TenantID() tenant.ID { return e.tenantID }

// OrderID returns the order the step ran on.
func (e *Effect) OrderID() string { return e.orderID }

// Status returns applied or failed.
func (e *Effect) Status() Status { return e.status }

// Reason returns why the step failed, or "".
func (e *Effect) Reason() Reason { return e.reason }

// OrderState returns the order's state once the step ran.
func (e *Effect) OrderState() order.State { return e.orderState }

// OccurredAt returns when the step ran.
func (e *Effect) OccurredAt() time.Time { return e.occurredAt }

// By returns the membership the step moved the order with.
func (e *Effect) By() membership.ID { return e.by }

// Dismissal returns the dismissal of the failed notice, nil while it stands.
func (e *Effect) Dismissal() *Dismissal { return e.dismissal }
