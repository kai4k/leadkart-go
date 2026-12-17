package consignmentnote

import "fmt"

// Status is the lifecycle position of a [ConsignmentNote] per BRD §6.6 and the dispatch saga
// (design X4E §2).
//
// State machine (strict):
//
//	pending → dispatching → dispatched → in_transit → delivered (terminal-success)
//	             ↓  ↑                               ↘ failed    (terminal-failure)
//	        dispatch_failed
//	pending, dispatch_failed → withdrawn (the order went back to quotation; its next pack refreshes the note to pending)
//	withdrawn → failed (the order was cancelled)
//
// A note is dispatching while the saga of one attempt runs (Orders locks the order, Inventory ships
// the stock); it ends dispatched, or dispatch_failed with the refusing module's code. dispatch_failed
// is not terminal: the note is one per order, so a failure the company can fix is tried again on the
// same note (dispatch_failed → dispatching). Only the saga moves a dispatching note: no person edge
// leaves it. Self-transitions are idempotent. Terminal states refuse outgoing transitions.
type Status string

// Closed catalogue. Wire-stable lowercase strings — match the CHECK
// constraint on dispatch.consignment_notes.status.
const (
	// StatusPending — note created (slot reserved) but not yet handed
	// to carrier. The carrier docket number may be unknown at this
	// stage; the warehouse fills it in when it asks to dispatch.
	StatusPending Status = "pending"

	// StatusDispatching — an attempt to send the goods is running: the request is with Orders and
	// Inventory, and the note reads dispatched or dispatch_failed when they answer.
	StatusDispatching Status = "dispatching"

	// StatusDispatchFailed — the last attempt was refused (see the failure code). Not terminal: a
	// new attempt may be requested on the same note.
	StatusDispatchFailed Status = "dispatch_failed"

	// StatusDispatched — note handed to carrier; docket number
	// confirmed; in carrier's possession.
	StatusDispatched Status = "dispatched"

	// StatusInTransit — carrier scan event confirms goods are moving.
	// Typically driven by carrier webhook.
	StatusInTransit Status = "in_transit"

	// StatusDelivered — carrier confirms delivery to consignee.
	// Terminal-success. Publishes `dispatch.consignment_delivered.v1`
	// — the Orders module's subscriber transitions Order to delivered.
	StatusDelivered Status = "delivered"

	// StatusFailed — carrier reports undeliverable (consignee absent,
	// address invalid, refused), or the order was cancelled. Terminal-failure.
	// Operator manually initiates RTO (return-to-origin) via separate flow.
	StatusFailed Status = "failed"

	// StatusWithdrawn — the order was sent back to quotation after the pack this note serves: the note is not
	// dispatched (as a failed one is not). Not terminal: the order's next pack refreshes it to pending, and a
	// cancelled order fails it.
	StatusWithdrawn Status = "withdrawn"
)

// String returns the wire form.
func (s Status) String() string { return string(s) }

// IsTerminal reports whether the status allows NO further transitions.
func (s Status) IsTerminal() bool { return s == StatusDelivered || s == StatusFailed }

// IsValid reports whether s is a known catalogue entry.
func (s Status) IsValid() bool {
	switch s {
	case StatusPending, StatusDispatching, StatusDispatchFailed, StatusDispatched, StatusInTransit, StatusDelivered, StatusFailed, StatusWithdrawn:
		return true
	}
	return false
}

// ParseStatus turns an untrusted string into a [Status] or returns
// [ErrInvalid] wrapped with the bad value.
func ParseStatus(raw string) (Status, error) {
	s := Status(raw)
	if !s.IsValid() {
		return "", fmt.Errorf("%w: status %q not in catalogue", ErrInvalid, raw)
	}
	return s, nil
}

// canAdvance reports whether cur → target is a permitted forward edge.
// Self-transitions handled BEFORE this function runs. A dispatching note admits only the two saga
// outcomes (and the order-cancelled failure); no person edge leaves it.
func canAdvance(cur, target Status) bool {
	switch cur {
	case StatusPending:
		return target == StatusDispatching || target == StatusFailed
	case StatusDispatching:
		return target == StatusDispatched || target == StatusDispatchFailed || target == StatusFailed
	case StatusDispatchFailed:
		return target == StatusDispatching || target == StatusFailed
	case StatusDispatched:
		return target == StatusInTransit || target == StatusDelivered || target == StatusFailed
	case StatusWithdrawn:
		return target == StatusFailed
	case StatusInTransit:
		return target == StatusDelivered || target == StatusFailed
	}
	return false
}
