package order

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
)

// TokenKind names what paid an order's token: a receipt earmarked to it (the token saga) or a cleared cheque line.
type TokenKind string

// The token kinds. Wire-stable: the column the ref is stored in follows the kind.
const (
	TokenReceipt       TokenKind = "receipt"
	TokenChequePayment TokenKind = "cheque_payment"
)

// TokenRef names the money that paid an order's token: the receipt, or the cheque line's payment. An order takes one
// token, by its ref, so a redelivered token is known and a second one is refused.
type TokenRef struct {
	Kind TokenKind
	ID   string
}

// IsZero reports whether the ref is unset (no token, or a token taken by hand, which names no money).
func (r TokenRef) IsZero() bool { return r.Kind == "" && r.ID == "" }

func (r TokenRef) validate() error {
	if r.Kind != TokenReceipt && r.Kind != TokenChequePayment {
		return fmt.Errorf("%w: token kind %q", ErrInvalid, r.Kind)
	}
	if r.ID == "" {
		return fmt.Errorf("%w: token ref id required", ErrInvalid)
	}
	return nil
}

// TokenRef returns the money that paid the order's token, and false when there is none (no token yet, or one
// taken by hand).
func (o *Order) TokenRef() (TokenRef, bool) { return o.tokenRef, !o.tokenRef.IsZero() }

// RecordToken takes ref as the order's token: quotation_approved → token_paid, remembering the ref. The same ref again
// is a no-op (a redelivery); a token_paid order with another ref, or one taken by hand, is [ErrTokenAlreadyRecorded];
// a cancelled order is [ErrCancelled]; any other state is [ErrNotAwaitingToken].
func (o *Order) RecordToken(ref TokenRef, actor memberid.ID, now time.Time) error {
	if taken, err := tokenTaken(o.state, o.tokenRef, ref); taken || err != nil {
		return err
	}
	if err := o.advance(StateTokenPaid, actor, now); err != nil {
		return err
	}
	o.tokenRef = ref
	return nil
}

// tokenTaken decides a token of ref for an order in state holding held: true when it is already taken (the same ref, a
// redelivery), an error when the order refuses it, and false with no error when the order is waiting for it.
func tokenTaken(state State, held, ref TokenRef) (bool, error) {
	if err := ref.validate(); err != nil {
		return false, err
	}
	switch state {
	case StateQuotationApproved:
		return false, nil
	case StateTokenPaid:
		if held == ref {
			return true, nil
		}
		return false, ErrTokenAlreadyRecorded
	case StateCancelled:
		return false, ErrCancelled
	}
	return false, fmt.Errorf("%w: the order is %s", ErrNotAwaitingToken, state)
}

// ReopenToken takes the token ref paid back: token_paid → quotation_approved, clearing the ref, when the money that
// paid it was returned (a cheque that bounced after it cleared). Any other state, or a token paid by other money, is
// left alone and false is returned.
func (o *Order) ReopenToken(ref TokenRef, actor memberid.ID, now time.Time) (bool, error) {
	if o.state != StateTokenPaid || ref.IsZero() || o.tokenRef != ref {
		return false, nil
	}
	if err := requireActorAndTime(actor, now); err != nil {
		return false, err
	}
	o.state = StateQuotationApproved
	o.tokenRef = TokenRef{}
	o.recordEvent(AdvancedEvent{
		OrderID: o.id, TenantID: o.tenantID, PriorState: StateTokenPaid, NewState: StateQuotationApproved,
		TransitionedAt: now, TransitionedByMembership: actor,
	})
	return true, nil
}

// ReopenReasonTokenWithdrawn is why an order goes back to quotation: the money that paid its token was taken away.
const ReopenReasonTokenWithdrawn = "token_withdrawn"

// ReturnToQuotation sends the order back to quotation_approved when the money that paid its token, ref, is taken away
// and the person chose to take the order back (apply credit, Task 9's receipt cancel). Only an order whose token is ref
// moves; any other is left alone and false is returned:
//
//   - token_paid holds no stock: it goes back as [Order.ReopenToken] does;
//   - confirmed or packed holds stock: it goes back asking Inventory to release it under releaseRequestID (required), and
//     waits for the answer ([Order.StockReleased]) before a confirm may run again. One [ReopenedEvent] carries the
//     request and the reservation the release voids if it has not run yet. The first confirm's facts go (F19): its
//     times, its credit terms and any credit override, so a reconfirm runs the whole confirm again;
//   - invoiced or later stays as it is (the invoice is issued; the token is the invoice's money now).
func (o *Order) ReturnToQuotation(ref TokenRef, releaseRequestID string, actor memberid.ID, now time.Time) (bool, error) {
	if ref.IsZero() || o.tokenRef != ref {
		return false, nil
	}
	switch o.state {
	case StateTokenPaid:
		return o.ReopenToken(ref, actor, now)
	case StateConfirmed, StatePacked:
	default:
		return false, nil
	}
	reopened, err := takeBack(o, StateQuotationApproved, releaseRequestID, ReopenReasonTokenWithdrawn, actor, now)
	if err != nil {
		return false, err
	}
	o.recordEvent(reopened)
	o.tokenRef = TokenRef{}
	return true, nil
}

// takeBack undoes a confirm: the order goes back to the state to and waits for Inventory to release its stock under
// releaseRequestID. The first confirm's facts go (F19), so a reconfirm runs the whole confirm again. The caller records
// the event it returns.
func takeBack(o *Order, to State, releaseRequestID, reason string, actor memberid.ID, now time.Time) (ReopenedEvent, error) {
	if err := requireActorAndTime(actor, now); err != nil {
		return ReopenedEvent{}, err
	}
	if strings.TrimSpace(releaseRequestID) == "" {
		return ReopenedEvent{}, fmt.Errorf("%w: a return to quotation names the release of the order's stock", ErrInvalid)
	}
	prior, reserved := o.state, o.reservationRequestID
	o.state = to
	o.stockReleaseRequestID, o.stockReleaseRequestedAt = releaseRequestID, &now
	o.stockReleaseAsk = StockReleaseAsk{PriorState: prior, ReservationRequestID: reserved, ReopenedAt: now, By: actor}
	if reason != ReopenReasonTokenWithdrawn {
		o.stockReleaseAsk.Reason = reason
	}
	o.reservationRequestID = ""
	o.forgetStock()
	o.confirmedAt, o.packedAt = nil, nil
	o.creditTermsDays = nil
	o.advanceRequiredPaise, o.advanceWaived = nil, false
	o.creditOverrideBy, o.creditOverrideReason, o.creditOverrideAt = "", "", nil
	return ReopenedEvent{
		OrderID: o.id, TenantID: o.tenantID, PriorState: prior, ReservationRequestID: reserved, ReleaseRequestID: releaseRequestID,
		Reason: reason, ReopenedAt: now, ReopenedByMembership: actor,
	}, nil
}

// KeepWithoutToken keeps a live order past its token (confirmed, packed, invoiced, dispatching, dispatched, delivered)
// going when the money that paid its token, ref, is taken away and the person chose to keep the order: only the ref goes.
// An order that went on while the choice travelled did what the person chose. A token_paid order (it goes back
// instead), a cancelled one, or another token, is left alone and false is returned.
func (o *Order) KeepWithoutToken(ref TokenRef) bool {
	if ref.IsZero() || o.tokenRef != ref {
		return false
	}
	switch o.state {
	case StateConfirmed, StatePacked, StateInvoiced, StateDispatching, StateDispatched, StateDelivered, StateComplete:
		o.tokenRef = TokenRef{}
		return true
	}
	return false
}

// requireActorAndTime is the author and the moment every order change names.
func requireActorAndTime(actor memberid.ID, now time.Time) error {
	if actor == "" {
		return fmt.Errorf("%w: actor required", ErrInvalid)
	}
	if now.IsZero() {
		return fmt.Errorf("%w: now required", ErrInvalid)
	}
	return nil
}

// MoveToken hands the token from to other live money, to: the money that paid it was returned, but the order holds other
// money that pays it, so it stays token_paid and only the ref changes. An order that is not token_paid with ref from
// is left alone and false is returned (a redelivery, or a token paid by other money).
func (o *Order) MoveToken(from, to TokenRef, actor memberid.ID, now time.Time) (bool, error) {
	if err := to.validate(); err != nil {
		return false, err
	}
	if to == from {
		return false, fmt.Errorf("%w: a token moves to other money", ErrInvalid)
	}
	if o.state != StateTokenPaid || from.IsZero() || o.tokenRef != from {
		return false, nil
	}
	if actor == "" || now.IsZero() {
		return false, fmt.Errorf("%w: actor and now required", ErrInvalid)
	}
	o.tokenRef = to
	o.recordEvent(TokenMovedEvent{OrderID: o.id, TenantID: o.tenantID, Prior: from, Token: to, MovedAt: now, MovedByMembership: actor})
	return true, nil
}

// StockReleaseAsk is what a return to quotation told Inventory when it asked for the order's stock to be released: kept
// while the release waits, so Try again ([Order.ResendStockRelease]) says the same thing.
type StockReleaseAsk struct {
	PriorState           State
	ReservationRequestID string
	ReopenedAt           time.Time
	By                   memberid.ID
	// Reason is why the order went back; "" is [ReopenReasonTokenWithdrawn].
	Reason string
}

// ErrNoStockReleasePending is returned by [Order.ResendStockRelease] when no release waits for Inventory's answer.
var ErrNoStockReleasePending = errors.New("order: no stock release is waiting")

// ResendStockRelease is "Try again" of a stalled stock release (ADR 0086 section 5): the order records the reopen again
// under the release request and the facts the first ask kept, and restarts its stall clock at now. Inventory decides each
// release request once and answers a repeat from its row, so a late first answer and this one release the stock once.
func (o *Order) ResendStockRelease(now time.Time) error {
	if o.stockReleaseRequestID == "" || o.stockReleaseAsk.ReopenedAt.IsZero() {
		return ErrNoStockReleasePending
	}
	if now.IsZero() {
		return fmt.Errorf("%w: a time is required", ErrInvalid)
	}
	ask := o.stockReleaseAsk
	o.stockReleaseRequestedAt = &now
	o.recordEvent(ReopenedEvent{
		OrderID: o.id, TenantID: o.tenantID, PriorState: ask.PriorState, ReservationRequestID: ask.ReservationRequestID,
		ReleaseRequestID: o.stockReleaseRequestID, Reason: ask.reopenReason(), ReopenedAt: ask.ReopenedAt, ReopenedByMembership: ask.By,
	})
	return nil
}

// StockReleaseAsk returns what the waiting release's first ask said (zero when none waits). Adapter only.
func (o *Order) StockReleaseAsk() StockReleaseAsk { return o.stockReleaseAsk }
