package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
	"github.com/leadkart/leadkart-go/internal/orders/domain/tokenanswer"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// The token saga (ADR 0086; one aggregate per transaction, owner 2026-12-15): a token is a receipt earmarked to its
// order. The money side records it pending under the customer's money lock (P, [RecordReceiptHandler]); the order takes
// it as its token, or refuses it, under its own row lock (O, [AcceptTokenReceiptHandler]) and answers by event; the
// money side holds it ([HoldEarmarkHandler]) or releases it with the reason ([ReleaseEarmarkHandler]) under P; and once
// the order's invoice is issued and its receivable open, the held amount is applied to the invoice, up to what the
// invoice still owes (F12), by whoever issued the invoice (F9). Order and money meet only by these in-module events:
// no transaction holds both an order row and a money lock on the way.
//
// Each step is idempotent by state: the order's token ref (a redelivery answers accepted again), the receipt's earmark
// (pending → held or released, held → applied), each moved under the row's lock. A step's late delivery finds the
// state it would set, or a state it may not touch, and does nothing.

// TokenMoney is what the money side of the token saga reads and writes with: the receipts, the credit applications the
// held amount becomes, the balances of the order's invoice (what it still owes), the invoice (who issued it and when),
// the company's business-day offset (the invoice's business day is the application's date), a clock and an id factory.
type TokenMoney struct {
	Receipts         receipt.Repository
	Applications     creditapplication.Repository
	Balances         creditapplication.BalanceReader
	Invoices         invoice.Repository
	Terms            InvoiceTermsReader
	Now              func() time.Time
	NewApplicationID func() creditapplication.ID
}

// check panics on a missing dependency (a wiring fault).
func (t TokenMoney) check(who string) {
	if t.Receipts == nil || t.Applications == nil || t.Balances == nil || t.Invoices == nil || t.Terms == nil || t.Now == nil ||
		t.NewApplicationID == nil {
		panic("command: " + who + " needs the receipts, the applications, the balances, the invoices, the terms, now and an application id factory")
	}
}

// applyToInvoice applies the order's held receipts to its invoice inv, dated the invoice's business day and authored by
// whoever issued it (the issuer pair stored on the invoice, F9): the same author on the invoice's money step and on a
// late acceptance. It runs under the customer's money lock.
func (t TokenMoney) applyToInvoice(ctx context.Context, tid tenant.ID, inv *invoice.Invoice) error {
	_, offset, err := t.Terms.InvoiceTerms(ctx, tid)
	if err != nil {
		return fmt.Errorf("read the business day's offset: %w", err)
	}
	issuer := inv.Issuer()
	return applyHeldEarmarks(ctx, earmarkDeps{TokenMoney: t, offsetMinutes: offset}, tid, inv.OrderID().String(), inv.ID().String(),
		expiry.BusinessDay(inv.IssuedAt(), offset), creditapplication.Author{MembershipID: issuer.MembershipID, OperatorPersonID: issuer.OperatorPersonID})
}

// earmarkDeps is [TokenMoney] with the company's business-day offset, read once by the caller (the invoice's balance is
// read at it).
type earmarkDeps struct {
	TokenMoney
	offsetMinutes int
}

// applyHeldEarmarks sets each held receipt of the order (in id order) against its invoice, under the customer's money
// lock the caller holds. owed is the invoice's outstanding amount read under that lock, again for each receipt (an
// application moves it); [receipt.Receipt.ApplyEarmark] takes min(on account, max(0, owed)) and moves the receipt to
// applied, the rest staying on account (F12), and a positive amount is written as one application, receipt → invoice,
// on appliedOn by author. A receipt not held (still pending, or applied by an earlier delivery) is left as it is, so a
// redelivery applies nothing twice; nothing moves while the invoice's receivable has not opened (its money step applies
// it then), nor while its order is cancelled and not settled (final money review I1, re-review N2: the settlement
// releases every held receipt and refunds or keeps it as the person chose; the order cannot be cancelled meanwhile, its
// cancel waits for this lock).
func applyHeldEarmarks(ctx context.Context, d earmarkDeps, tid tenant.ID, orderID, invoiceID string, appliedOn time.Time,
	author creditapplication.Author) error {
	ref := creditapplication.DocRef{Kind: creditapplication.TargetInvoice, ID: invoiceID}
	owed := func(ctx context.Context) (int64, bool, error) {
		got, err := d.Balances.Balances(ctx, tid, d.offsetMinutes, []creditapplication.DocRef{ref})
		if err != nil {
			return 0, false, fmt.Errorf("read the invoice's balance: %w", err)
		}
		b, ok := got[ref]
		return b.OutstandingPaise, ok && !b.ReceivableOpening && !b.OrderSettling, nil
	}
	if _, open, err := owed(ctx); err != nil || !open {
		return err
	}
	ids, err := d.Receipts.ListEarmarkedByOrder(ctx, tid, orderID)
	if err != nil {
		return fmt.Errorf("list the order's earmarked receipts: %w", err)
	}
	now := d.Now().UTC()
	for _, id := range ids {
		var take int64
		var customer string
		if err := d.Receipts.UpdateByID(ctx, tid, id, func(r *receipt.Receipt) (bool, error) {
			if r.Earmark() != receipt.EarmarkHeld {
				return false, nil // pending: the order has not answered yet
			}
			amount, _, err := owed(ctx)
			if err != nil {
				return false, err
			}
			var moved bool
			take, moved = r.ApplyEarmark(amount, now)
			customer = r.CustomerLeadID()
			return moved, nil
		}); err != nil {
			return fmt.Errorf("apply the held receipt %s: %w", id, err)
		}
		if take == 0 {
			continue // not held, or the invoice owes nothing: all of it stays on account
		}
		batch, err := creditapplication.NewBatch(creditapplication.NewInput{TenantID: tid, PartyID: customer, SourceKind: creditapplication.SourceReceipt,
			SourceID: id.String(), AppliedOn: appliedOn, Lines: []creditapplication.Line{{TargetKind: creditapplication.TargetInvoice, TargetID: invoiceID,
				AmountPaise: take}}, Author: author, Now: now, NewID: d.NewApplicationID})
		if err != nil {
			return fmt.Errorf("the held receipt %s's application: %w", id, err)
		}
		if err := d.Applications.Add(ctx, batch); err != nil {
			return fmt.Errorf("write the held receipt %s's application: %w", id, err)
		}
	}
	return nil
}

// ----- the order's side (O) ---------------------------------------------------------------------------------------

// AcceptTokenReceiptCommand is a receipt recorded for an order (orders.receipt_recorded.v2 with an order_id); By
// recorded it.
type AcceptTokenReceiptCommand struct {
	TenantID  tenant.ID
	OrderID   order.ID
	ReceiptID receipt.ID
	By        membership.ID
}

// AcceptTokenReceiptHandler is the order's answer to a receipt earmarked to it, under the order's row lock only (O): it
// takes the receipt as its token ([order.Order.RecordToken], quotation_approved → token_paid) and enqueues
// orders.order_token_accepted.v1, or refuses it and enqueues orders.order_token_refused.v1 with the reason
// (order_cancelled, token_already_recorded, order_not_awaiting_token).
//
// The order answers each receipt once (Task 7 review C1): the answer is written to the order's answer ledger
// ([tokenanswer.Repository], keyed by the receipt) in the transaction that decides it, and a redelivered receipt gets the
// stored answer again, never a new decision. Without it, a refusal (a cheque paid the token) followed by the cheque's
// bounce (the order waits for its token again) would let a redelivery take the receipt whose release is on its way.
// The ledger is read after the order's lock is taken, so two deliveries of one receipt queue on the order and the second
// reads the first's answer. The receipt is read in the same transaction without a lock (its earmark moves only under
// the money lock, which this transaction never takes or waits for), for the order it names.
type AcceptTokenReceiptHandler struct {
	uow      pg.UnitOfWork
	orders   order.Repository
	receipts receipt.Repository
	answers  tokenanswer.Repository
	events   OutboxEnqueuer
	now      func() time.Time
}

// NewAcceptTokenReceiptHandler wires the handler. Every dependency is required.
func NewAcceptTokenReceiptHandler(uow pg.UnitOfWork, orders order.Repository, receipts receipt.Repository, answers tokenanswer.Repository,
	events OutboxEnqueuer, now func() time.Time) AcceptTokenReceiptHandler {
	if uow == nil || orders == nil || receipts == nil || answers == nil || events == nil || now == nil {
		panic("command: NewAcceptTokenReceiptHandler needs the unit of work, the orders, the receipts, the answers, the outbox and a clock")
	}
	return AcceptTokenReceiptHandler{uow: uow, orders: orders, receipts: receipts, answers: answers, events: events, now: now}
}

// Handle answers under the order's lock and enqueues the answer in the same transaction: the stored answer when the
// order answered the receipt before, else a new decision, recorded. A receipt that is not there is receipt.ErrNotFound,
// one earmarked to another order [order.ErrInvalid] (a malformed event); a domain refusal is the refused answer and
// returns nil.
func (h AcceptTokenReceiptHandler) Handle(ctx context.Context, cmd AcceptTokenReceiptCommand) error {
	tid, err := uuid.Parse(cmd.TenantID.String())
	if err != nil || cmd.OrderID == "" || cmd.ReceiptID == "" {
		return fmt.Errorf("orders accept_token_receipt: %w: the company, the order and the receipt are required", order.ErrInvalid)
	}
	err = h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		var answer *tokenanswer.Answer
		if err := h.orders.UpdateByID(ctx, cmd.TenantID, cmd.OrderID, func(o *order.Order) (bool, error) {
			stored, err := h.answers.GetByID(ctx, cmd.TenantID, tokenanswer.ID(cmd.ReceiptID))
			switch {
			case err == nil:
				answer = stored // a redelivery: the answer the order gave the first time
				return false, nil
			case !errors.Is(err, tokenanswer.ErrNotFound):
				return false, fmt.Errorf("read the order's answer: %w", err)
			}
			moved, decided, err := h.decide(ctx, cmd, o)
			if err != nil || decided == nil {
				return false, err
			}
			if err := h.answers.Add(ctx, decided); err != nil {
				return false, fmt.Errorf("record the order's answer: %w", err)
			}
			answer = decided
			return moved, nil
		}); err != nil {
			return err
		}
		if answer == nil {
			return nil
		}
		return h.events.EnqueueInTx(ctx, answerEvent(tid, answer))
	})
	if err != nil {
		return fmt.Errorf("orders accept_token_receipt: %w", err)
	}
	return nil
}

// decide is the order's first answer to the receipt: accepted when the order takes it as its token (moved: the order
// changed), refused with the reason when the order cannot. A receipt no longer pending (it was released or cancelled
// without an answer of this order) gets no answer (nil).
func (h AcceptTokenReceiptHandler) decide(ctx context.Context, cmd AcceptTokenReceiptCommand, o *order.Order) (bool, *tokenanswer.Answer, error) {
	r, err := h.receipts.GetByID(ctx, cmd.TenantID, cmd.ReceiptID)
	if err != nil {
		return false, nil, fmt.Errorf("read the receipt: %w", err)
	}
	if r.OrderID() != cmd.OrderID.String() {
		return false, nil, fmt.Errorf("%w: the receipt is not earmarked to the order", order.ErrInvalid)
	}
	if r.Earmark() != receipt.EarmarkPending {
		return false, nil, nil
	}
	in := tokenanswer.NewInput{TenantID: cmd.TenantID, OrderID: cmd.OrderID.String(), ReceiptID: tokenanswer.ID(cmd.ReceiptID),
		Outcome: tokenanswer.Accepted, By: cmd.By, At: h.now().UTC()}
	err = o.RecordToken(order.TokenRef{Kind: order.TokenReceipt, ID: cmd.ReceiptID.String()}, cmd.By, in.At)
	if err == nil {
		a, err := tokenanswer.New(in)
		return true, a, err
	}
	reason, refused := tokenRefusal(err)
	if !refused {
		return false, nil, err
	}
	in.Outcome, in.Reason = tokenanswer.Refused, reason
	a, err := tokenanswer.New(in)
	return false, a, err
}

// answerEvent is the order's answer on the wire.
func answerEvent(tid uuid.UUID, a *tokenanswer.Answer) integrationevents.Event {
	if a.Outcome() == tokenanswer.Accepted {
		return integrationevents.OrderTokenAcceptedV1{TenantIDClaim: tid, OrderID: a.OrderID(), ReceiptID: a.ReceiptID().String(),
			AcceptedAtUTC: a.AnsweredAt()}
	}
	return integrationevents.OrderTokenRefusedV1{TenantIDClaim: tid, OrderID: a.OrderID(), ReceiptID: a.ReceiptID().String(),
		Reason: string(a.Reason()), RefusedAtUTC: a.AnsweredAt()}
}

// tokenRefusal is the reason of an order's refusal of a token, and false for any other error.
func tokenRefusal(err error) (tokenanswer.Reason, bool) {
	switch {
	case errors.Is(err, order.ErrCancelled):
		return tokenanswer.ReasonOrderCancelled, true
	case errors.Is(err, order.ErrTokenAlreadyRecorded):
		return tokenanswer.ReasonTokenAlreadyRecorded, true
	case errors.Is(err, order.ErrNotAwaitingToken):
		return tokenanswer.ReasonOrderNotAwaitingToken, true
	}
	return "", false
}

// ----- the money side (P) -----------------------------------------------------------------------------------------

// HoldEarmarkCommand is the order's acceptance of a token receipt (orders.order_token_accepted.v1).
type HoldEarmarkCommand struct {
	TenantID  tenant.ID
	OrderID   order.ID
	ReceiptID receipt.ID
}

// HoldEarmarkHandler holds a receipt the order accepted as its token (pending → held), under the customer's money lock
// (P), and, when the order's invoice was issued and its receivable opened meanwhile (the order moved on while the
// acceptance was in flight), applies it to the invoice in the same transaction ([applyHeldEarmarks]).
type HoldEarmarkHandler struct {
	uow    pg.UnitOfWork
	money  MoneyLocker
	tokens TokenMoney
}

// NewHoldEarmarkHandler wires the handler. Every dependency is required.
func NewHoldEarmarkHandler(uow pg.UnitOfWork, money MoneyLocker, tokens TokenMoney) HoldEarmarkHandler {
	if uow == nil || money == nil {
		panic("command: NewHoldEarmarkHandler needs the unit of work and the money lock")
	}
	tokens.check("NewHoldEarmarkHandler")
	return HoldEarmarkHandler{uow: uow, money: money, tokens: tokens}
}

// Handle holds the receipt and applies it when the invoice owes. A redelivery finds it held or applied and holds
// nothing; the application finds nothing held and applies nothing.
func (h HoldEarmarkHandler) Handle(ctx context.Context, cmd HoldEarmarkCommand) error {
	err := h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		customer, err := earmarkedCustomer(ctx, h.tokens.Receipts, cmd.TenantID, cmd.OrderID, cmd.ReceiptID)
		if err != nil {
			return err
		}
		if err := h.money.LockMoney(ctx, cmd.TenantID, customer); err != nil {
			return fmt.Errorf("lock the customer's money: %w", err)
		}
		now := h.tokens.Now().UTC()
		if err := h.tokens.Receipts.UpdateByID(ctx, cmd.TenantID, cmd.ReceiptID, func(r *receipt.Receipt) (bool, error) {
			return r.HoldEarmark(now), nil
		}); err != nil {
			return fmt.Errorf("hold the receipt: %w", err)
		}
		inv, err := h.tokens.Invoices.GetByOrderID(ctx, cmd.TenantID, cmd.OrderID)
		if errors.Is(err, invoice.ErrNotFound) {
			return nil // not invoiced yet: the invoice's money step applies it
		}
		if err != nil {
			return fmt.Errorf("read the order's invoice: %w", err)
		}
		return h.tokens.applyToInvoice(ctx, cmd.TenantID, inv)
	})
	if err != nil {
		return fmt.Errorf("orders hold_earmark: %w", err)
	}
	return nil
}

// ReleaseEarmarkCommand is the order's refusal of a token receipt (orders.order_token_refused.v1), with the reason.
type ReleaseEarmarkCommand struct {
	TenantID  tenant.ID
	OrderID   order.ID
	ReceiptID receipt.ID
	Reason    receipt.ReleaseReason
}

// ReleaseEarmarkHandler releases a pending receipt the order refused, with the reason, under the customer's money lock
// (P): its money is the customer's credit again. A receipt already held, released or applied is left as it is (a
// refusal never undoes an acceptance, and a redelivery releases nothing twice).
//
// A refusal because the order is cancelled (order_cancelled) releases nothing (final money review I2), and neither does a
// refusal for any other reason (token_already_recorded, order_not_awaiting_token) whose release runs once the order is
// cancelled (re-review N1): the cancel counted the pending receipt as money on the order, so the cancel's settlement is
// the single owner of it and alone releases it and refunds it or keeps it as the person chose, whatever order the
// refusal and the settlement run in. The order is read under P without its lock: cancelled is terminal, and the cancel
// holds P to its commit, so a cancel that counted the receipt is seen. Every such receipt was recorded before the cancel
// (a receipt is never recorded for a cancelled order: [RecordReceiptHandler] reads the order under P), and every cancel
// is settled (a dead-lettered settlement is replayed: it is ReplaySafe), so none waits for nothing.
type ReleaseEarmarkHandler struct {
	uow      pg.UnitOfWork
	money    MoneyLocker
	orders   order.Repository
	receipts receipt.Repository
	now      func() time.Time
}

// NewReleaseEarmarkHandler wires the handler. Every dependency is required.
func NewReleaseEarmarkHandler(uow pg.UnitOfWork, money MoneyLocker, orders order.Repository, receipts receipt.Repository, now func() time.Time) ReleaseEarmarkHandler {
	if uow == nil || money == nil || orders == nil || receipts == nil || now == nil {
		panic("command: NewReleaseEarmarkHandler needs the unit of work, the money lock, the orders, the receipts and a clock")
	}
	return ReleaseEarmarkHandler{uow: uow, money: money, orders: orders, receipts: receipts, now: now}
}

// Handle releases the receipt. A reason outside the set is [receipt.ErrInvalid] (a malformed event), refused before any
// lock; order_cancelled does nothing, nor does any refusal once the order is cancelled.
func (h ReleaseEarmarkHandler) Handle(ctx context.Context, cmd ReleaseEarmarkCommand) error {
	if !cmd.Reason.IsValid() {
		return fmt.Errorf("orders release_earmark: %w: release reason %q", receipt.ErrInvalid, cmd.Reason)
	}
	if cmd.Reason == receipt.ReleaseOrderCancelled {
		return nil // the cancel's settlement releases it
	}
	err := h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		customer, err := earmarkedCustomer(ctx, h.receipts, cmd.TenantID, cmd.OrderID, cmd.ReceiptID)
		if err != nil {
			return err
		}
		if err := h.money.LockMoney(ctx, cmd.TenantID, customer); err != nil {
			return fmt.Errorf("lock the customer's money: %w", err)
		}
		o, err := h.orders.GetByID(ctx, cmd.TenantID, cmd.OrderID)
		if err != nil {
			return fmt.Errorf("read the order: %w", err)
		}
		if o.State() == order.StateCancelled {
			return nil // the cancel counted it: its settlement releases it (N1)
		}
		now := h.now().UTC()
		return h.receipts.UpdateByID(ctx, cmd.TenantID, cmd.ReceiptID, func(r *receipt.Receipt) (bool, error) {
			if r.Earmark() != receipt.EarmarkPending {
				return false, nil
			}
			return r.ReleaseEarmark(cmd.Reason, now)
		})
	})
	if err != nil {
		return fmt.Errorf("orders release_earmark: %w", err)
	}
	return nil
}

// earmarkedCustomer reads the receipt without a lock, before the money lock, for its customer (a receipt's customer
// and order never change): the customer whose lock the step takes. A receipt that is not there is receipt.ErrNotFound;
// one earmarked to another order is [receipt.ErrInvalid] (a malformed event).
func earmarkedCustomer(ctx context.Context, receipts receipt.Repository, tid tenant.ID, orderID order.ID, id receipt.ID) (string, error) {
	r, err := receipts.GetByID(ctx, tid, id)
	if err != nil {
		return "", fmt.Errorf("read the receipt: %w", err)
	}
	if r.OrderID() == "" || r.OrderID() != orderID.String() {
		return "", fmt.Errorf("%w: the receipt is not earmarked to order %s", receipt.ErrInvalid, orderID)
	}
	return r.CustomerLeadID(), nil
}
