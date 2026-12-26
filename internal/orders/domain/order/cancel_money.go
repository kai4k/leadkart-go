package order

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
)

// Cancelling an order with money on it is one step, and the person decides what the money does (apply credit spec,
// "Cancelling with money on it", owner 2026-12-15): keep it as an advance for the customer (credit to apply), or refund
// it now. Go never picks a default. The order stores the choice; the money moves in the cancel's settlement, under the
// customer's money lock, by the order's cancelled event.

// Sentinels of the money choice.
var (
	// ErrMoneyChoiceRequired — money is on the order and the cancel names no choice for it (422 validation_failed,
	// errors.money = ["required"]).
	ErrMoneyChoiceRequired = errors.New("order: the money on the order needs a choice")
	// ErrRefundRequired — the money is refunded but the cancel gives no refund instruction (422 validation_failed,
	// errors.refund = ["required"]).
	ErrRefundRequired = errors.New("order: a refund needs its method and date")
)

// MoneyChoice is what a cancel does with the money on the order.
type MoneyChoice string

// The closed set; they match the CHECK of orders.orders.cancel_money. "" is no money on the order.
const (
	MoneyKeepAsAdvance MoneyChoice = "keep_as_advance"
	MoneyRefund        MoneyChoice = "refund"
)

// IsValid reports whether m is in the closed set ("" is not: it is the absence of a choice).
func (m MoneyChoice) IsValid() bool { return m == MoneyKeepAsAdvance || m == MoneyRefund }

// RefundInstruction is how a refunded order's money is paid back: the method, the bank reference and the day. It is no
// order state: it travels in the order's cancelled event to the settlement, which refunds by it. Method is a plain
// string (payment imports order); the ports and the settlement check it with payment.Method(m).IsValid().
type RefundInstruction struct {
	Method     string
	Reference  string
	RefundedOn time.Time
}

// check refuses an instruction without its method or its day.
func (r RefundInstruction) check() error {
	if strings.TrimSpace(r.Method) == "" || r.RefundedOn.IsZero() {
		return fmt.Errorf("%w: a refund names its method and its day", ErrInvalid)
	}
	return nil
}

// CheckMoneyChoice checks a cancel's money choice against the money on the order, onOrderPaise (what the cancel frees,
// [FreedMoney]): money on it and no choice is [ErrMoneyChoiceRequired]; a refund without an instruction
// [ErrRefundRequired]; an instruction without a refund, or a choice outside the set, [ErrInvalid]. With nothing on the
// order no choice is needed (one given is kept: it settles nothing).
func CheckMoneyChoice(onOrderPaise int64, money MoneyChoice, refund *RefundInstruction) error {
	switch {
	case money != "" && !money.IsValid():
		return fmt.Errorf("%w: money choice %q", ErrInvalid, money)
	case refund != nil && money != MoneyRefund:
		return fmt.Errorf("%w: a refund instruction goes with the choice to refund", ErrInvalid)
	case money == "" && len(CancelMoneyChoices(onOrderPaise)) > 0:
		return fmt.Errorf("%w: %d paise are on the order", ErrMoneyChoiceRequired, onOrderPaise)
	case money == MoneyRefund && refund == nil:
		return ErrRefundRequired
	}
	return nil
}

// MoneyFacts is what an order's money stands at, read in one statement: the order's state; whether it has an invoice
// and whether that invoice's receivable has opened (its event may still be on its way); the receivable's figures; the
// money of its receipts still earmarked to it (pending or held, not cancelled); and its payments, net (refunds, cheque
// returns and transfers out negative). The newest days the money came in date a refund of it (F18: never before the
// money): the newest earmarked receipt's received_on, the newest payment's moment (full and token kinds), the newest
// application of credit to its invoice; each zero when there is none.
type MoneyFacts struct {
	State             State
	Invoiced          bool
	ReceivableOpen    bool
	BilledPaise       int64
	CreditedPaise     int64
	WrittenOffPaise   int64
	OutstandingPaise  int64
	EarmarkedPaise    int64
	NetPaymentsPaise  int64
	NewestEarmarkedOn time.Time
	NewestPaymentAt   time.Time
	NewestAppliedOn   time.Time
}

// FreedMoney is the money a cancel of the order frees, the money the person is asked about (F2): its earmarked token
// receipts, plus
//
//   - invoiced or dispatched (the settlement's cancellation note credits the invoice's billed − credited − written off):
//     max(0, (billed − credited − written off) − outstanding), what the bill took in. A written-off part is never freed;
//   - delivered or later with an invoice (no automatic note): max(0, −outstanding), an overpaid invoice's credit;
//   - no invoice, or an invoice whose receivable has not opened yet (F4): the order's net payments, at least 0.
func FreedMoney(f MoneyFacts) int64 {
	switch {
	case !f.Invoiced || !f.ReceivableOpen:
		return f.EarmarkedPaise + max(0, f.NetPaymentsPaise)
	case f.State == StateInvoiced || f.State == StateDispatching || f.State == StateDispatched:
		return f.EarmarkedPaise + max(0, f.BilledPaise-f.CreditedPaise-f.WrittenOffPaise-f.OutstandingPaise)
	}
	return f.EarmarkedPaise + max(0, -f.OutstandingPaise)
}

// RefundableOf is the money on the order that may be paid back, or kept as an advance, once its receipts are released
// (spec "Refunds"; the refund cap and the cancel's settlement): with an invoice, its credit not yet applied,
// max(0, −outstanding); never invoiced, its money paid, max(0, net payments) (F16). The other is 0. An invoice whose
// receivable has not opened has no balance to judge it by: the caller decides that first.
func RefundableOf(f MoneyFacts) (invoiceCredit, net int64) {
	if f.Invoiced {
		return max(0, -f.OutstandingPaise), 0
	}
	return 0, max(0, f.NetPaymentsPaise)
}

// ChequeRef is a cheque allocated to an order that has not cleared yet, in hand or deposited: money coming. A cancel
// with one refuses (409 order_has_cheques_in_hand, F3b): the person hands it back or re-allocates it first.
type ChequeRef struct {
	ID          string
	Number      string
	AmountPaise int64
	Status      string
}

// ErrChequesInHand — cheques allocated to the order are still in hand or deposited (409 order_has_cheques_in_hand).
var ErrChequesInHand = errors.New("order: cheques for the order are still in hand")

// ChequesInHandError lists the cheques that stop a cancel; it is [ErrChequesInHand].
type ChequesInHandError struct {
	Cheques []ChequeRef
}

// Error names how many cheques wait.
func (e *ChequesInHandError) Error() string {
	return fmt.Sprintf("%s: %d cheque(s)", ErrChequesInHand, len(e.Cheques))
}

// Unwrap is [ErrChequesInHand].
func (e *ChequesInHandError) Unwrap() error { return ErrChequesInHand }

// CancelMoney returns what the cancel did with the money on the order, or "" (not cancelled, or no money on it).
func (o *Order) CancelMoney() MoneyChoice { return o.cancelMoney }

// ClearToken drops the order's token ref when it names ref, the money that paid the token, now cancelled, and reports
// whether it did: the order no longer names money it does not hold. The order does not move and records nothing. A
// token_paid order keeps its ref (its token is the order's whole step, which only the person's choice moves); another
// ref, or none, is left alone.
func (o *Order) ClearToken(ref TokenRef) bool {
	if ref.IsZero() || o.tokenRef != ref || o.state == StateTokenPaid {
		return false
	}
	o.tokenRef = TokenRef{}
	return true
}

// CancelBlocker is why a cancel's money cannot be decided now ("" when it can): the first the cancel meets.
type CancelBlocker string

// The blockers, in the order the cancel checks them.
const (
	// BlockedByCheques — a cheque allocated to the order is still in hand or deposited (409 order_has_cheques_in_hand).
	BlockedByCheques CancelBlocker = "cheques_in_hand"
	// BlockedByOpening — the order's invoice has no receivable yet, so what the cancel frees is not known (409
	// receivable_opening).
	BlockedByOpening CancelBlocker = "receivable_opening"
)

// CancelOffer is what a cancel of the order does with its money, as the cancel decides it: the money it frees
// ([FreedMoney]), the choices it accepts for it (none when nothing is freed or when blocked), and what blocks it.
type CancelOffer struct {
	FreedPaise int64
	Choices    []MoneyChoice
	Blocker    CancelBlocker
}

// CancelMoneyChoices is what a cancel accepts for freedPaise on the order: keeping it as an advance or paying it back;
// nothing when nothing is on it (no choice is needed). [CheckMoneyChoice] requires one exactly when this lists some.
func CancelMoneyChoices(freedPaise int64) []MoneyChoice {
	if freedPaise <= 0 {
		return nil
	}
	return []MoneyChoice{MoneyKeepAsAdvance, MoneyRefund}
}

// OfferCancelMoney is the one rule of a cancel's money, run by the cancel command (under the locks) and the order read:
// chequesInHand is how many cheques allocated to the order are in hand or deposited. Cheques block first, then an
// invoice whose receivable has not opened.
func OfferCancelMoney(f MoneyFacts, chequesInHand int) CancelOffer {
	offer := CancelOffer{FreedPaise: FreedMoney(f)}
	switch {
	case chequesInHand > 0:
		offer.Blocker = BlockedByCheques
	case f.Invoiced && !f.ReceivableOpen:
		offer.Blocker = BlockedByOpening
	default:
		offer.Choices = CancelMoneyChoices(offer.FreedPaise)
	}
	return offer
}

// ErrNotCancelled — the order is not cancelled, so there is no cancellation to send again.
var ErrNotCancelled = errors.New("order: not cancelled")

// CancelRequest is the cancel's whole request to the settlement, a business fact the order keeps with the cancel (the
// same change): where it was cancelled from, what was chosen for the money and how a refund is paid, who cancelled
// (the actor the order moved with, an operator's session membership included, and LeadKart's operator person when staff
// cancelled), and when the request was last sent (the stall clock; a retry restarts it). The settlement and a retry both
// read it from here, never from the event.
type CancelRequest struct {
	PriorState       State
	Refund           *RefundInstruction
	By               memberid.ID
	OperatorPersonID string
	RequestedAt      time.Time
}

// CancelRequest returns the cancel's request, false for an order that is not cancelled.
func (o *Order) CancelRequest() (CancelRequest, bool) {
	if o.cancelledAt == nil {
		return CancelRequest{}, false
	}
	return o.cancelRequest, true
}

// ResendCancellation asks the settlement again, as the cancel did: the same request from the order, under the same order,
// with the stall clock restarted at now (ADR 0086 §5). The settlement is idempotent by order, so a late first answer and
// this one settle once. An order that is not cancelled is [ErrNotCancelled].
func (o *Order) ResendCancellation(now time.Time) error {
	if o.cancelledAt == nil {
		return ErrNotCancelled
	}
	if now.IsZero() {
		return fmt.Errorf("%w: now is required", ErrInvalid)
	}
	o.cancelRequest.RequestedAt = now.UTC()
	o.recordEvent(o.cancelledEvent())
	return nil
}

// cancelledEvent is the [CancelledEvent] of the stored cancel.
func (o *Order) cancelledEvent() CancelledEvent {
	r := o.cancelRequest
	return CancelledEvent{OrderID: o.id, ReservationRequestID: o.reservationRequestID, TenantID: o.tenantID, PriorState: r.PriorState, Reason: o.cancellationReason, Money: o.cancelMoney,
		Refund: r.Refund, CancelledAt: *o.cancelledAt, CancelledByMembership: r.By, CancelledByOperatorPersonID: r.OperatorPersonID}
}
