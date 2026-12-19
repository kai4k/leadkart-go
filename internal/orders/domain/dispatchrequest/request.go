// Package dispatchrequest owns Orders' decision ledger of the dispatch saga (design X4E §1, §2): one
// [Request] per dispatch attempt Dispatch sent, keyed by the attempt id. Orders records its decision here,
// in the same transaction as the order's change and the reply, so a redelivered request is answered again
// from the ledger and a stale one is never accepted late.
package dispatchrequest

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// ErrInvalid is the sentinel for constructor and input violations.
var ErrInvalid = errors.New("dispatchrequest: invalid")

// ErrInvalidTransition is returned for an edge the ledger does not allow (started is the only open state).
var ErrInvalidTransition = errors.New("dispatchrequest: invalid state transition")

// ID is the dispatch attempt id (a UUIDv7 Dispatch minted).
type ID string

// String returns the underlying UUID string.
func (id ID) String() string { return string(id) }

// IsZero reports whether id is unset.
func (id ID) IsZero() bool { return id == "" }

// Status is the decision recorded for an attempt.
type Status string

// Closed catalogue, wire-stable: the CHECK of orders.dispatch_requests.status.
const (
	// StatusStarted: the order is locked (dispatching) and Inventory has been asked to ship.
	StatusStarted Status = "started"
	// StatusDispatched: the stock shipped and the order is dispatched.
	StatusDispatched Status = "dispatched"
	// StatusRefused: refused at the start, or after Inventory refused (the order is back to invoiced).
	StatusRefused Status = "refused"
)

// String returns the wire form.
func (s Status) String() string { return string(s) }

// Reason is why an attempt was refused: a closed list of wire codes, Orders' own and the ones Inventory's refusal
// carries. They are the codes Dispatch stores as the note's failure code.
type Reason string

// Closed catalogue, wire-stable.
const (
	// ReasonOrderNotInvoiced: the order is unknown to the company, or has no invoice yet.
	ReasonOrderNotInvoiced Reason = "order_not_invoiced"
	// ReasonOrderNotDispatchable: the order has an invoice but is in a state goods do not leave from (cancelled,
	// already dispatching, dispatched or later).
	ReasonOrderNotDispatchable Reason = "order_not_dispatchable"
	// ReasonOrderStockMismatch: Orders: the order confirmed no items; Inventory: the hold is not equal to them.
	ReasonOrderStockMismatch Reason = "order_stock_mismatch"
	// ReasonOrderStockNotHeld (Inventory): the order holds no stock to ship.
	ReasonOrderStockNotHeld Reason = "order_stock_not_held"
	// ReasonOrderStockExpired (Inventory): a held batch is past its printed expiry month.
	ReasonOrderStockExpired Reason = "order_stock_expired"
	// ReasonPaymentGateNotMet (Orders): the company's dispatch rule asks money the order has not received yet.
	ReasonPaymentGateNotMet Reason = "payment_gate_not_met"
)

// String returns the wire form.
func (r Reason) String() string { return string(r) }

// IsValid reports whether r is in the catalogue.
func (r Reason) IsValid() bool { return slices.Contains(reasonCatalogue, r) }

// reasonCatalogue is the closed list, in one place.
var reasonCatalogue = []Reason{
	ReasonOrderNotInvoiced, ReasonOrderNotDispatchable, ReasonOrderStockMismatch,
	ReasonOrderStockNotHeld, ReasonOrderStockExpired, ReasonPaymentGateNotMet,
}

// Reasons is the closed list of refusal reasons (a copy), for the contract test that compares it with
// Inventory's shipment refusals and Dispatch's failure codes.
func Reasons() []Reason { return slices.Clone(reasonCatalogue) }

// ParseReason converts an untrusted wire string (an Inventory refusal) to a [Reason], or [ErrInvalid].
func ParseReason(raw string) (Reason, error) {
	r := Reason(raw)
	if !r.IsValid() {
		return "", fmt.Errorf("%w: reason %q not in catalogue", ErrInvalid, raw)
	}
	return r, nil
}

// Item is one product of the order's confirmed items, summed per product.
type Item struct {
	ProductID string `json:"product_id"`
	Quantity  int64  `json:"quantity"`
}

// Request is the aggregate root: one row of orders.dispatch_requests.
type Request struct {
	id                ID
	tenantID          tenant.ID
	orderID           order.ID
	consignmentNoteID string
	status            Status
	reason            Reason
	items             []Item
	requestedBy       membership.ID
	decidedAt         *time.Time
	updatedAt         time.Time
}

// Input is what [NewStarted] and [NewRefused] take.
type Input struct {
	ID                ID
	TenantID          tenant.ID
	OrderID           order.ID
	ConsignmentNoteID string
	Items             []Item
	RequestedBy       membership.ID
	Now               time.Time
}

func (in Input) validate() error {
	switch {
	case in.ID.IsZero():
		return fmt.Errorf("%w: attempt id required", ErrInvalid)
	case in.TenantID == "":
		return fmt.Errorf("%w: tenant_id required", ErrInvalid)
	case in.OrderID.IsZero():
		return fmt.Errorf("%w: order_id required", ErrInvalid)
	case strings.TrimSpace(in.ConsignmentNoteID) == "":
		return fmt.Errorf("%w: consignment_note_id required", ErrInvalid)
	case in.RequestedBy == "":
		return fmt.Errorf("%w: requested_by required", ErrInvalid)
	case in.Now.IsZero():
		return fmt.Errorf("%w: now required", ErrInvalid)
	}
	return nil
}

// NewStarted records an accepted attempt: the order is locked and Items (non-empty) go to Inventory.
func NewStarted(in Input) (*Request, error) {
	if err := in.validate(); err != nil {
		return nil, err
	}
	if len(in.Items) == 0 {
		return nil, fmt.Errorf("%w: items required", ErrInvalid)
	}
	return &Request{
		id: in.ID, tenantID: in.TenantID, orderID: in.OrderID, consignmentNoteID: in.ConsignmentNoteID,
		status: StatusStarted, items: append([]Item(nil), in.Items...), requestedBy: in.RequestedBy, updatedAt: in.Now,
	}, nil
}

// NewRefused records an attempt Orders refused at the start; reason is the wire code. Items may be empty
// (the order may not exist, or have no confirmed items).
func NewRefused(in Input, reason Reason) (*Request, error) {
	if err := in.validate(); err != nil {
		return nil, err
	}
	if !reason.IsValid() {
		return nil, fmt.Errorf("%w: reason %q not in catalogue", ErrInvalid, reason)
	}
	decided := in.Now
	return &Request{
		id: in.ID, tenantID: in.TenantID, orderID: in.OrderID, consignmentNoteID: in.ConsignmentNoteID,
		status: StatusRefused, reason: reason, items: append([]Item(nil), in.Items...), requestedBy: in.RequestedBy,
		decidedAt: &decided, updatedAt: in.Now,
	}, nil
}

// Snapshot is the persistence DTO for [UnmarshalFromDB].
type Snapshot struct {
	ID                ID
	TenantID          tenant.ID
	OrderID           order.ID
	ConsignmentNoteID string
	Status            Status
	Reason            Reason
	Items             []Item
	RequestedBy       membership.ID
	DecidedAt         *time.Time
	UpdatedAt         time.Time
}

// UnmarshalFromDB rehydrates without validating. Adapter only.
func UnmarshalFromDB(s Snapshot) *Request {
	return &Request{
		id: s.ID, tenantID: s.TenantID, orderID: s.OrderID, consignmentNoteID: s.ConsignmentNoteID,
		status: s.Status, reason: s.Reason, items: append([]Item(nil), s.Items...), requestedBy: s.RequestedBy,
		decidedAt: s.DecidedAt, updatedAt: s.UpdatedAt,
	}
}

// MarkDispatched settles a started attempt as dispatched. Idempotent on dispatched; a refused one is
// [ErrInvalidTransition].
func (r *Request) MarkDispatched(now time.Time) error {
	switch r.status {
	case StatusDispatched:
		return nil
	case StatusStarted:
	default:
		return fmt.Errorf("%w: %s → %s not permitted", ErrInvalidTransition, r.status, StatusDispatched)
	}
	r.settle(StatusDispatched, "", now)
	return nil
}

// MarkRefused settles a started attempt as refused with Inventory's reason. Idempotent on refused; a
// dispatched one is [ErrInvalidTransition].
func (r *Request) MarkRefused(reason Reason, now time.Time) error {
	if !reason.IsValid() {
		return fmt.Errorf("%w: reason %q not in catalogue", ErrInvalid, reason)
	}
	switch r.status {
	case StatusRefused:
		return nil
	case StatusStarted:
	default:
		return fmt.Errorf("%w: %s → %s not permitted", ErrInvalidTransition, r.status, StatusRefused)
	}
	r.settle(StatusRefused, reason, now)
	return nil
}

func (r *Request) settle(to Status, reason Reason, now time.Time) {
	r.status, r.reason, r.decidedAt, r.updatedAt = to, reason, &now, now
}

// ID is the attempt id.
func (r *Request) ID() ID { return r.id }

// TenantID is the owning tenant.
func (r *Request) TenantID() tenant.ID { return r.tenantID }

// OrderID is the order the attempt targets.
func (r *Request) OrderID() order.ID { return r.orderID }

// ConsignmentNoteID is the note that started the attempt.
func (r *Request) ConsignmentNoteID() string { return r.consignmentNoteID }

// Status is the decision.
func (r *Request) Status() Status { return r.status }

// Reason is the refusal code; empty unless refused.
func (r *Request) Reason() Reason { return r.reason }

// Items returns a copy of the confirmed items sent to Inventory.
func (r *Request) Items() []Item { return append([]Item(nil), r.items...) }

// RequestedBy is the member who pressed Dispatch.
func (r *Request) RequestedBy() membership.ID { return r.requestedBy }

// DecidedAt is when the attempt was settled; nil while started.
func (r *Request) DecidedAt() *time.Time { return r.decidedAt }

// UpdatedAt is the last change.
func (r *Request) UpdatedAt() time.Time { return r.updatedAt }
