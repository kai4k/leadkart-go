package command

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/advancerefund"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receivable"
)

// Refusals of a receipt cancel's choice for its order and its money (spec "Cancelling with money on it").
var (
	// ErrOrderChoice — the choice for the receipt's order is missing, not in the set, or given for a receipt of no
	// order (422 validation_failed, errors.order = ["required"] | ["invalid"] | ["not_allowed"]; a [*FieldError]).
	ErrOrderChoice = errors.New("orders cancel_receipt: the choice for the receipt's order")
	// ErrOrderChoiceNotAllowed — the order's state does not offer the choice (409 order_choice_not_allowed): keep on a
	// token_paid order, any choice once the token is applied or the order is past packed.
	ErrOrderChoiceNotAllowed = errors.New("orders cancel_receipt: the order does not offer this choice")
	// ErrRefundNotPermitted — a refund asked by a caller who may not record payments (403).
	ErrRefundNotPermitted = errors.New("orders cancel_receipt: a refund needs the right to record payments")
	// ErrRefundBeforeMoney — the refund is dated before the newest money it pays back came in (422 validation_failed,
	// errors["refund.refunded_on"] = ["before_money"], F18).
	ErrRefundBeforeMoney = errors.New("orders cancel_receipt: the refund is dated before the money")
)

// FieldError is a refusal of one field of a write: 422 validation_failed with errors[Field] = [Reason]. Err is the
// sentinel it is (errors.Is), so a caller that does not map fields still knows the refusal.
type FieldError struct {
	Field  string
	Reason string
	Err    error
}

// Error names the field and why.
func (e *FieldError) Error() string { return fmt.Sprintf("%v: %s %s", e.Err, e.Field, e.Reason) }

// Unwrap is the sentinel.
func (e *FieldError) Unwrap() error { return e.Err }

// OrderMoneyReader reads what an order's money stands at (one statement: [order.MoneyFacts]) and the cheques allocated
// to it not cleared yet, in the caller's transaction. Both readers of a cancel's money ask it: the receipt cancel under
// the customer's money lock, the order's step under the order's lock and the customer's. It also answers whether a
// refund's reference is another payment's already, which a cancel reads before any lock.
type OrderMoneyReader interface {
	// GetOrderMoneyFacts reads the order's money facts, leaving exceptReceiptID ("" for none) out of the earmarked
	// figures, or order.ErrNotFound.
	GetOrderMoneyFacts(ctx context.Context, tid tenant.ID, orderID, exceptReceiptID string) (order.MoneyFacts, error)
	// ListChequesInHandForOrder reads the cheques allocated to the order in hand or deposited, in id order.
	ListChequesInHandForOrder(ctx context.Context, tid tenant.ID, orderID string) ([]order.ChequeRef, error)
	// PaymentReferenceTaken reports whether a payment of the company has the reference already, compared as stored (a
	// payment's reference is the company's once: uq_orders_payments_external_reference).
	PaymentReferenceTaken(ctx context.Context, tid tenant.ID, reference string) (bool, error)
	// ChequeReturnedSincePaise is the cheque money the bank returned on the order (cheque_return payments) recorded after
	// since: what an order_transfer receipt's cancel undoes ([receipt.Receipt.CheckTransferCancel]).
	ChequeReturnedSincePaise(ctx context.Context, tid tenant.ID, orderID string, since time.Time) (int64, error)
}

// CancelReceiptCommand is the input of POST /receipts/{id}/cancellations: cancel a receipt entered by mistake, and say
// what its order does (one step: the person decides, nothing silent).
type CancelReceiptCommand struct {
	TenantID tenant.ID
	// By is the membership the order's step moves the order with (actorTenant: an operator's session membership
	// included, F8).
	By membership.ID
	// Author is who cancels it: a member, or LeadKart's operator person inside the company's operator scope.
	Author    creditapplication.Author
	ReceiptID receipt.ID
	// Reason is why (1 to receipt.MaxCancelReasonChars characters once trimmed); each reversal carries it too.
	Reason string
	// Order is the person's choice for a token receipt's order ([receipt.OrderChoice]; "" when none is left).
	Order receipt.OrderChoice
	// Money and Refund are the order cancel's money fields, with Order cancel_order only (ruling Q4).
	Money  order.MoneyChoice
	Refund *order.RefundInstruction
	// CanRefund is whether the caller may record payments (a refund needs it, 403 otherwise).
	CanRefund bool
}

// CancelReceiptHandler cancels a receipt in ONE tenant transaction under the customer's money lock (P, the lock rules
// R1-R5 of [MoneyLocker]); it never locks the order. The receipt and its order are read without a lock first: what the
// person may choose for the order is decided on them ([orderChoices]), before P. Under P, for cancel_order, the money on
// the order besides this receipt is measured ([order.FreedMoney]) and the money choice checked against it, and a cheque
// still in hand for the order refuses. Then, under the receipt's row lock, the choice is decided again on the receipt as
// it stands (its earmark may have moved), every live application from it gives its amount back and is reversed (their
// inserts make the targets owe again), and the receipt is cancelled: a held token is released (receipt_cancelled). Its
// event, orders.receipt_cancelled.v1, carries the choice to the order's step ([ApplyReceiptCancelHandler]).
type CancelReceiptHandler struct {
	uow      pg.UnitOfWork
	money    MoneyLocker
	orders   order.Repository
	receipts receipt.Repository
	apps     creditapplication.Repository
	balances creditapplication.BalanceReader
	onOrder  OrderMoneyReader
	clock    businessClock
	newAppID func() creditapplication.ID
}

// NewCancelReceiptHandler wires the handler; balances answers whether an invoice the receipt was applied to is frozen by
// its order's pending settlement, terms gives the business day, now and newAppID are required.
func NewCancelReceiptHandler(uow pg.UnitOfWork, money MoneyLocker, orders order.Repository, receipts receipt.Repository, apps creditapplication.Repository,
	balances creditapplication.BalanceReader, onOrder OrderMoneyReader, terms InvoiceTermsReader, now func() time.Time,
	newAppID func() creditapplication.ID) CancelReceiptHandler {
	if uow == nil || money == nil || orders == nil || receipts == nil || apps == nil || balances == nil || onOrder == nil || newAppID == nil {
		panic("command: NewCancelReceiptHandler needs the unit of work, the money lock, the orders, the receipts, the applications, the balances, the order money and newAppID")
	}
	return CancelReceiptHandler{uow: uow, money: money, orders: orders, receipts: receipts, apps: apps, balances: balances, onOrder: onOrder,
		clock: newBusinessClock(terms, now), newAppID: newAppID}
}

// Handle cancels the receipt. Refusals, the first met answering (a refusal writes nothing):
//
//  1. the input alone, before any read: the choice outside the set ([FieldError] order invalid); money fields with a
//     choice other than cancel_order ([FieldError] money / refund not_allowed); for a refund, [ErrRefundNotPermitted]
//     without the right, then the instruction's method ([FieldError] refund.method invalid) and day after the business
//     day ([FieldError] refund.refunded_on date_in_future, [ErrFutureDate]) and its reference ([FieldError]
//     refund.reference too_long, invalid_characters);
//  2. from the unlocked reads: a refund reference another payment has ([checkRefundReference]), receipt.ErrNotFound, receipt.ErrAlreadyCancelled, receipt.ErrEarmarkPending (409
//     receipt_token_pending), then the choice against the receipt's earmark and its order's state ([orderChoices]:
//     [FieldError] order required or not_allowed, [ErrOrderChoiceNotAllowed]);
//  3. under P: an order_transfer receipt no cheque of its order returned since the settlement undoes
//     (receipt.ErrTransferNotReturned, 409 order_transfer_not_returned); then, for cancel_order: a cheque for the order in hand or deposited (*order.ChequesInHandError, 409
//     order_has_cheques_in_hand), then [order.CheckMoneyChoice] on the money besides this receipt ([FieldError] money or
//     refund required), then a refund dated before that money came in ([FieldError] refund.refunded_on before_money);
//  4. under the receipt's row lock: the order read again (unlocked) and the choice decided again on both ([ErrOrderChoiceNotAllowed] when the earmark or the order's state moved meanwhile), then
//     the receipt's own refusals (receipt.ErrRefunded, receipt.ErrInvalid for the reason and the author).
func (h CancelReceiptHandler) Handle(ctx context.Context, cmd CancelReceiptCommand) error {
	if cmd.TenantID == "" {
		return errors.New("orders cancel_receipt: tenant id required")
	}
	today, offset, err := h.clock.businessDay(ctx, cmd.TenantID)
	if err != nil {
		return fmt.Errorf("orders cancel_receipt: %w", err)
	}
	if err := checkCancelInput(cmd, today); err != nil {
		return err
	}
	if err := checkRefundReference(ctx, h.onOrder, cmd.TenantID, cmd.Refund); err != nil {
		return err
	}
	now := h.clock.now().UTC()
	return h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		seen, o, err := h.readUnlocked(ctx, cmd)
		if err != nil {
			return err
		}
		if err := h.money.LockMoney(ctx, cmd.TenantID, seen.CustomerLeadID()); err != nil {
			return fmt.Errorf("lock the customer's money: %w", err)
		}
		if err := h.checkTransferCancel(ctx, cmd.TenantID, seen); err != nil {
			return err
		}
		if seen.OrderID() != "" {
			if o, err = h.rereadOrder(ctx, cmd, seen); err != nil {
				return err
			}
		}
		forOrder := receipt.ForOrder{Choice: cmd.Order, Money: cmd.Money, Refund: cmd.Refund}
		if cmd.Order != receipt.OrderNoChoice && o != nil {
			forOrder.OrderStateSeen = o.State() // what the person chose on: the order's step knows when it has moved since
		}
		if cmd.Order == receipt.OrderCancel {
			if forOrder.MoneySeenPaise, err = h.moneyBesides(ctx, cmd, seen, offset); err != nil {
				return err
			}
		}
		return h.receipts.UpdateByID(ctx, cmd.TenantID, cmd.ReceiptID, func(r *receipt.Receipt) (bool, error) {
			if err := recheckOrderChoice(cmd.Order, r, o); err != nil {
				return false, err // the earmark moved while this cancel waited for P
			}
			return true, h.cancel(ctx, cmd, r, forOrder, today, now, offset)
		})
	})
}

// checkCancelInput refuses what the input alone decides: the choice outside the set, money fields with a choice other
// than cancel_order, and for a refund the right to record payments, the instruction's method and its day.
func checkCancelInput(cmd CancelReceiptCommand, today time.Time) error {
	if !cmd.Order.IsValid() {
		return &FieldError{Field: "order", Reason: "invalid", Err: ErrOrderChoice}
	}
	if cmd.Order != receipt.OrderCancel {
		switch {
		case cmd.Money != "":
			return &FieldError{Field: "money", Reason: "not_allowed", Err: order.ErrInvalid}
		case cmd.Refund != nil:
			return &FieldError{Field: "refund", Reason: "not_allowed", Err: order.ErrInvalid}
		}
		return nil
	}
	return checkMoneyInput(cmd.Money, cmd.Refund, cmd.CanRefund, today)
}

// checkMoneyInput refuses what a cancel's money fields alone decide, before any read or lock (an order's cancel, and a
// receipt cancel that cancels its order): a choice outside the set ([FieldError] money invalid); a refund instruction
// without the choice to refund ([FieldError] refund not_allowed); a refund by a caller who may not record payments
// ([ErrRefundNotPermitted], 403); the instruction's method, one the payments know and not order_transfer ([FieldError]
// refund.method invalid), its day, named and not after the business day today ([FieldError] refund.refunded_on
// required, date_in_future), and its reference ([checkRefundReferenceText]). These are every refund field the settlement
// later writes (the refund payment's method, reference and day; each advance refund's method, reference and day), so
// no settlement fails on an instruction the cancel took.
func checkMoneyInput(money order.MoneyChoice, refund *order.RefundInstruction, canRefund bool, today time.Time) error {
	switch {
	case money != "" && !money.IsValid():
		return &FieldError{Field: "money", Reason: "invalid", Err: order.ErrInvalid}
	case refund != nil && money != order.MoneyRefund:
		return &FieldError{Field: "refund", Reason: "not_allowed", Err: order.ErrInvalid}
	case money == order.MoneyRefund && !canRefund:
		return ErrRefundNotPermitted
	case refund == nil:
		return nil
	}
	if m := payment.Method(refund.Method); !m.IsValid() || m == payment.MethodOrderTransfer {
		return &FieldError{Field: "refund.method", Reason: "invalid", Err: order.ErrInvalid}
	}
	if refund.RefundedOn.IsZero() {
		return &FieldError{Field: "refund.refunded_on", Reason: "required", Err: order.ErrRefundRequired}
	}
	if fieldcheck.CalendarDate(refund.RefundedOn).After(today) {
		return &FieldError{Field: "refund.refunded_on", Reason: "date_in_future", Err: ErrFutureDate}
	}
	return checkRefundReferenceText(refund.Reference)
}

// maxRefundReferenceChars is the longest refund reference: the settlement writes it on a refund payment and on advance
// refunds, so it fits both.
const maxRefundReferenceChars = min(payment.MaxExternalReferenceChars, advancerefund.MaxReferenceChars)

// checkRefundReferenceText refuses a refund reference the settlement could not write, by the rule [payment.New] and
// [advancerefund.New] apply ([fieldcheck.Text]): trimmed, more than [maxRefundReferenceChars] characters ([FieldError]
// refund.reference too_long) or holding NUL (invalid_characters). None is allowed (a refund in cash has none).
func checkRefundReferenceText(reference string) error {
	if _, err := fieldcheck.Text(order.ErrInvalid, "reference", reference, maxRefundReferenceChars, true); err != nil {
		reason := "too_long"
		if errors.Is(err, textlimit.ErrInvalidCharacters) {
			reason = "invalid_characters"
		}
		return &FieldError{Field: "refund.reference", Reason: reason, Err: err}
	}
	return nil
}

// checkRefundReference refuses, from an unlocked read before any lock, a refund whose reference another payment of the
// company has already (ruling C2): the settlement writes its refund payment with it, and a payment's reference is the
// company's once, so it could only fail there. [payment.ErrAlreadyExistsForExternalReference] (409
// payment_duplicate_reference). A payment that takes the reference after this read makes the settlement fail as a
// recorded outcome (refund_duplicate_reference), never a retry. No refund, or no reference, reads nothing.
func checkRefundReference(ctx context.Context, onOrder OrderMoneyReader, tid tenant.ID, refund *order.RefundInstruction) error {
	if refund == nil {
		return nil
	}
	reference := strings.TrimSpace(refund.Reference)
	if reference == "" {
		return nil
	}
	taken, err := onOrder.PaymentReferenceTaken(ctx, tid, reference)
	if err != nil {
		return fmt.Errorf("read the refund's reference: %w", err)
	}
	if taken {
		return fmt.Errorf("%w: the refund's reference", payment.ErrAlreadyExistsForExternalReference)
	}
	return nil
}

// readUnlocked reads the receipt and its order without a lock (the receipt's customer and order never change; the
// order is not this transaction's to lock), refuses a receipt cancelled or still pending, and decides the choice on what
// it read ([checkOrderChoice]).
func (h CancelReceiptHandler) readUnlocked(ctx context.Context, cmd CancelReceiptCommand) (*receipt.Receipt, *order.Order, error) {
	seen, err := h.receipts.GetByID(ctx, cmd.TenantID, cmd.ReceiptID)
	if err != nil {
		return nil, nil, err
	}
	switch {
	case seen.IsCancelled():
		return nil, nil, fmt.Errorf("%w: %s", receipt.ErrAlreadyCancelled, seen.ID())
	case seen.Earmark() == receipt.EarmarkPending:
		return nil, nil, fmt.Errorf("%w: %s", receipt.ErrEarmarkPending, seen.ID())
	}
	var o *order.Order
	if seen.OrderID() != "" {
		if o, err = h.orders.GetByID(ctx, cmd.TenantID, order.ID(seen.OrderID())); err != nil {
			return nil, nil, fmt.Errorf("read the receipt's order: %w", err)
		}
	}
	if err := checkOrderChoice(cmd.Order, seen, o); err != nil {
		return nil, nil, err
	}
	return seen, o, nil
}

// rereadOrder reads the receipt's order again, under P and without a lock (the order row is O: never locked here, R3), so
// the choice is decided on the order as it stands now: it may have moved while this cancel waited for P. nil for a
// receipt that has an order.
func (h CancelReceiptHandler) rereadOrder(ctx context.Context, cmd CancelReceiptCommand, seen *receipt.Receipt) (*order.Order, error) {
	o, err := h.orders.GetByID(ctx, cmd.TenantID, order.ID(seen.OrderID()))
	if err != nil {
		return nil, fmt.Errorf("read the receipt's order under the money lock: %w", err)
	}
	return o, nil
}

// orderChoices is what the person may choose for the order of receipt r (o: its order, nil for none), the spec's table
// (F10): a held token whose order still takes it as its token offers back_to_quotation and cancel_order on a token_paid
// order, and keep too on a confirmed or packed one; any other receipt offers none (a receipt of no order, released, or
// applied, or a held token whose order is past packed: its cancel releases it). earmarked says whether the receipt still
// names its order as its token (held or applied): a choice there is refused as the order's state (409), elsewhere as
// the field (422).
func orderChoices(r *receipt.Receipt, o *order.Order) (choices []receipt.OrderChoice, earmarked bool) {
	switch r.Earmark() {
	case receipt.EarmarkApplied:
		return nil, true
	case receipt.EarmarkHeld:
	default:
		return nil, false
	}
	if o == nil {
		return nil, true
	}
	if ref, ok := o.TokenRef(); !ok || ref != (order.TokenRef{Kind: order.TokenReceipt, ID: r.ID().String()}) {
		return nil, true
	}
	switch o.State() {
	case order.StateTokenPaid:
		return []receipt.OrderChoice{receipt.OrderBackToQuotation, receipt.OrderCancel}, true
	case order.StateConfirmed, order.StatePacked:
		return []receipt.OrderChoice{receipt.OrderKeep, receipt.OrderBackToQuotation, receipt.OrderCancel}, true
	}
	return nil, true
}

// checkOrderChoice refuses a choice the receipt and its order do not offer ([orderChoices]): none given where one is
// offered (errors.order required), one given for a receipt that keeps no order waiting (errors.order not_allowed), one
// the order's state does not offer ([ErrOrderChoiceNotAllowed]).
func checkOrderChoice(choice receipt.OrderChoice, r *receipt.Receipt, o *order.Order) error {
	choices, earmarked := orderChoices(r, o)
	switch {
	case choice == receipt.OrderNoChoice && len(choices) > 0:
		return &FieldError{Field: "order", Reason: "required", Err: ErrOrderChoice}
	case choice == receipt.OrderNoChoice || slices.Contains(choices, choice):
		return nil
	case !earmarked:
		return &FieldError{Field: "order", Reason: "not_allowed", Err: ErrOrderChoice}
	}
	return fmt.Errorf("%w: %s with the receipt %s", ErrOrderChoiceNotAllowed, choice, r.Earmark())
}

// recheckOrderChoice decides the choice again on the receipt as it stands under its row lock: its earmark may have moved
// while this cancel waited for P (applied by its order's invoice, released by its order's cancel). A choice the first
// read offered and the receipt no longer does is refused as the first check refuses one the order's state does not
// offer, [ErrOrderChoiceNotAllowed] (409): the input was right a moment ago, so this is a state conflict, not a field.
func recheckOrderChoice(choice receipt.OrderChoice, r *receipt.Receipt, o *order.Order) error {
	err := checkOrderChoice(choice, r, o)
	if err == nil || choice == receipt.OrderNoChoice {
		return err
	}
	return fmt.Errorf("%w: %s with the receipt %s", ErrOrderChoiceNotAllowed, choice, r.Earmark())
}

// moneyBesides measures, under P, the money on the receipt's order besides this receipt (what cancelling the order
// would free: [order.FreedMoney]) and checks the money choice against it, after refusing a cheque still in hand for the
// order (F3b), and a refund dated before the newest of that money (F18). It is the money the person was asked about,
// carried to the order's step (MoneySeenPaise), which refuses the cancel when it has changed (F3a).
func (h CancelReceiptHandler) moneyBesides(ctx context.Context, cmd CancelReceiptCommand, r *receipt.Receipt, offset int) (int64, error) {
	return checkCancelMoney(ctx, h.onOrder, cmd.TenantID, r.OrderID(), r.ID().String(), cmd.Money, cmd.Refund, offset)
}

// checkCancelMoney is the money check of a cancel of the order, run under the customer's money lock (for the order's own
// cancel, under the order's lock first, R1): a cheque allocated to the order still in hand or deposited refuses
// (*order.ChequesInHandError, F3b); an invoiced order whose receivable has not opened yet refuses (receivable.ErrOpening,
// 409 receivable_opening, F4: its balance, so what the cancel frees, is not known yet); the money the cancel frees,
// leaving exceptReceiptID out ("" for none; [order.FreedMoney]), must have its choice ([order.CheckMoneyChoice]:
// [FieldError] money or refund required); a refund is never dated before the newest of that money came in ([FieldError]
// refund.refunded_on before_money, F18). It returns the money the person was asked about.
func checkCancelMoney(ctx context.Context, onOrder OrderMoneyReader, tid tenant.ID, orderID, exceptReceiptID string, money order.MoneyChoice,
	refund *order.RefundInstruction, offset int) (int64, error) {
	cheques, err := onOrder.ListChequesInHandForOrder(ctx, tid, orderID)
	if err != nil {
		return 0, fmt.Errorf("read the order's cheques in hand: %w", err)
	}
	if len(cheques) > 0 {
		return 0, &order.ChequesInHandError{Cheques: cheques}
	}
	facts, err := onOrder.GetOrderMoneyFacts(ctx, tid, orderID, exceptReceiptID)
	if err != nil {
		return 0, fmt.Errorf("read the money on the order: %w", err)
	}
	offer := order.OfferCancelMoney(facts, len(cheques))
	if offer.Blocker == order.BlockedByOpening {
		return 0, fmt.Errorf("%w: the order's invoice", receivable.ErrOpening)
	}
	freed := offer.FreedPaise
	if err := order.CheckMoneyChoice(freed, money, refund); err != nil {
		return 0, moneyChoiceField(err)
	}
	if refund != nil && fieldcheck.CalendarDate(refund.RefundedOn).Before(newestMoneyOn(facts, offset)) {
		return 0, &FieldError{Field: "refund.refunded_on", Reason: "before_money", Err: ErrRefundBeforeMoney}
	}
	return freed, nil
}

// moneyChoiceField is a refusal of [order.CheckMoneyChoice] on its field.
func moneyChoiceField(err error) error {
	switch {
	case errors.Is(err, order.ErrMoneyChoiceRequired):
		return &FieldError{Field: "money", Reason: "required", Err: err}
	case errors.Is(err, order.ErrRefundRequired):
		return &FieldError{Field: "refund", Reason: "required", Err: err}
	}
	return &FieldError{Field: "money", Reason: "invalid", Err: err}
}

// newestMoneyOn is the newest business day the order's money came in: an earmarked receipt's received_on, a payment's
// moment on the company's day, credit applied to its invoice. Zero when none.
func newestMoneyOn(f order.MoneyFacts, offset int) time.Time {
	newest := f.NewestEarmarkedOn
	if !f.NewestPaymentAt.IsZero() {
		newest = laterOf(newest, expiry.BusinessDay(f.NewestPaymentAt, offset))
	}
	return laterOf(newest, f.NewestAppliedOn)
}

func laterOf(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// cancel gives every live application of the receipt its amount back, cancels the receipt with the person's word to its
// order, and writes the reversals of its applications in one batch (dated the business day, with the cancel's reason
// and author): one insert and one recompute per document, whatever the number of applications. It
// runs inside the receipt's row lock under P, so a reversal of one of its applications queues behind it; the
// applications are read there, and the receipt's cancelled event reaches the outbox after the reversals. An application
// into an invoice whose order is cancelled and not settled yet refuses the cancel (creditapplication.ErrOrderSettling,
// re-review N2): the settlement decides that invoice's money on the figures the cancel showed.
func (h CancelReceiptHandler) cancel(ctx context.Context, cmd CancelReceiptCommand, r *receipt.Receipt, forOrder receipt.ForOrder, today, now time.Time, offset int) error {
	live, err := h.apps.ListLiveBySource(ctx, cmd.TenantID, r.ID().String())
	if err != nil {
		return fmt.Errorf("list the receipt's applications: %w", err)
	}
	var reversals *creditapplication.Batch
	if len(live) > 0 {
		if err := checkNotSettling(ctx, h.balances, cmd.TenantID, offset, live); err != nil {
			return err
		}
		if reversals, err = creditapplication.NewReversals(live, cmd.Reason, cmd.Author, today, now, h.newAppID); err != nil {
			return err
		}
	}
	for _, a := range live {
		if err := r.RestoreCredit(a.AmountPaise(), now); err != nil {
			return err
		}
	}
	if err := r.Cancel(cmd.Reason, cmd.Author, cmd.By, forOrder, now); err != nil {
		return err
	}
	if reversals == nil {
		return nil
	}
	if err := h.apps.Add(ctx, reversals); err != nil {
		return fmt.Errorf("write the reversals: %w", err)
	}
	return nil
}

// checkTransferCancel refuses, under P, the cancel of an order_transfer receipt no cheque return of its order since the
// settlement wrote it undoes ([receipt.Receipt.CheckTransferCancel]); the transfer's created_at is the settlement's
// moment (written in its transaction). Any other receipt reads nothing.
func (h CancelReceiptHandler) checkTransferCancel(ctx context.Context, tid tenant.ID, r *receipt.Receipt) error {
	if r.Method() != payment.MethodOrderTransfer {
		return nil
	}
	returned, err := h.onOrder.ChequeReturnedSincePaise(ctx, tid, r.FromOrderID(), r.CreatedAt())
	if err != nil {
		return fmt.Errorf("the cheque returns on the transfer's order: %w", err)
	}
	return r.CheckTransferCancel(returned)
}
