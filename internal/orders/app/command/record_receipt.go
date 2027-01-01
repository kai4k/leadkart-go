package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/authorship"
	"github.com/leadkart/leadkart-go/internal/common/fieldcheck"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditapplication"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/payment"
	"github.com/leadkart/leadkart-go/internal/orders/domain/receipt"
)

// RecordReceiptCommand is the input of POST /receipts: customer money received, with or without bills.
type RecordReceiptCommand struct {
	TenantID tenancy.ID
	// By is the member who records it: the receipt's creator (created_by_membership_id, as every orders document).
	By memberid.ID
	// Author authors the applications made at entry: a member, or LeadKart's operator person inside the company's
	// operator scope (the real author). Required when Applications are given.
	Author         creditapplication.Author
	CustomerLeadID string
	AmountPaise    int64
	// Method is a payment method other than a cheque (the cheque register's) and order_transfer (the cancel
	// settlement's).
	Method           string
	Reference, Notes string
	// ReceivedOn is the day the money came; zero is the business day, after it is [ErrFutureDate].
	ReceivedOn time.Time
	// Applications set the receipt against named invoices and opening bills as it is entered; the rest stays on
	// account (an advance).
	Applications []creditapplication.Line
	// OrderID earmarks the receipt as the token of an order waiting for one (quotation_approved): it is saved pending,
	// whole, with no applications, and the order answers by event (the token saga). "" is a plain receipt.
	OrderID string
}

// RecordReceiptResult names the new receipt and its number (RCT-0001).
type RecordReceiptResult struct {
	ReceiptID receipt.ID
	Number    string
}

// RecordReceiptHandler records a receipt in ONE tenant transaction under the customer's money lock (P, the lock rules
// R1-R5 of [MoneyLocker]): the named bills are read and checked under P, the receipt's number is taken, then the
// receipt and its applications (one batch, source the new receipt, applied on the day it was received) are written.
// Two receipts racing for one bill queue on P and cannot both take it.
type RecordReceiptHandler struct {
	uow      pg.UnitOfWork
	money    MoneyLocker
	orders   order.Repository
	receipts receipt.Repository
	apps     creditapplication.Repository
	balances creditapplication.BalanceReader
	numbers  documentnumber.Allocator
	parties  InvoicePartiesReader
	advances AdvanceRulesReader
	clock    businessClock
	newID    func() receipt.ID
	newAppID func() creditapplication.ID
}

// NewRecordReceiptHandler wires the handler; orders answers a token receipt's order (an unlocked read), terms gives
// the business day and the advance a token must meet, now, newID and newAppID are required.
func NewRecordReceiptHandler(uow pg.UnitOfWork, money MoneyLocker, orders order.Repository, receipts receipt.Repository,
	apps creditapplication.Repository, balances creditapplication.BalanceReader, numbers documentnumber.Allocator, parties InvoicePartiesReader, terms ReceiptRules,
	now func() time.Time, newID func() receipt.ID, newAppID func() creditapplication.ID) RecordReceiptHandler {
	if uow == nil || money == nil || orders == nil || receipts == nil || apps == nil || balances == nil || numbers == nil || parties == nil || terms == nil || newID == nil || newAppID == nil {
		panic("command: NewRecordReceiptHandler needs the unit of work, the money lock, the orders, the receipts, the applications, the balances, the numbers, the parties, the company's rules, newID and newAppID")
	}
	return RecordReceiptHandler{uow: uow, money: money, orders: orders, receipts: receipts, apps: apps, balances: balances, numbers: numbers, parties: parties,
		advances: terms, clock: newBusinessClock(terms, now), newID: newID, newAppID: newAppID}
}

// Handle records the receipt. Refusals, the first met answering (a refusal writes nothing and takes no number, F22):
//
//  1. decided by the command alone, before any lock: [ErrFutureDate] (received after the business day);
//     creditapplication.ErrInvalid (the applications' shape); the receipt's own ([receipt.CheckNew]:
//     receipt.ErrChequeUseRegister, receipt.ErrTransferBySettlementOnly, receipt.ErrInvalid, applications above the
//     amount included);
//  2. from unlocked reads before P: a token receipt's order that is not there (order.ErrNotFound), is another
//     customer's (creditapplication.ErrNotSameParty) or is not waiting for its token (order.ErrNotAwaitingToken); the
//     order read again under P (still unlocked) refuses the same, so a cancel that held P first is seen; a
//     bill that is not there or is another customer's (a *settlement.LineError on target_id); a token below the
//     advance its order owes (*receipt.BelowAdvanceError);
//  3. under P, [creditapplication.CheckLines] against the bills as they stand (a line's receivable_opening,
//     target_not_open, applied_before_document, exceeds_outstanding);
//  4. after the number: receipt.ErrDuplicateReference (the company's unique reference; the rollback gives the number
//     back).
func (h RecordReceiptHandler) Handle(ctx context.Context, cmd RecordReceiptCommand) (RecordReceiptResult, error) {
	if cmd.TenantID == "" {
		return RecordReceiptResult{}, errors.New("orders record_receipt: tenant id required")
	}
	// the policy, once: the business day the date is judged on, and the offset the bills are dated by
	today, offset, err := h.clock.businessDay(ctx, cmd.TenantID)
	if err != nil {
		return RecordReceiptResult{}, fmt.Errorf("orders record_receipt: %w", err)
	}
	receivedOn, err := notAfter(today, fieldcheck.CalendarDate(cmd.ReceivedOn))
	if err != nil {
		return RecordReceiptResult{}, fmt.Errorf("orders record_receipt: %w", err)
	}
	id, now := h.newID(), h.clock.now().UTC()
	in := receipt.NewInput{ID: id, TenantID: cmd.TenantID, CustomerLeadID: cmd.CustomerLeadID, AmountPaise: cmd.AmountPaise,
		Method: payment.Method(cmd.Method), Reference: cmd.Reference, Notes: cmd.Notes, ReceivedOn: receivedOn, OrderID: cmd.OrderID, By: authorship.Member(cmd.By, cmd.Author.OperatorPersonID), Actor: cmd.By, OperatorPersonID: cmd.Author.OperatorPersonID, Now: now}
	var batch *creditapplication.Batch // none when the receipt is applied to nothing yet
	if len(cmd.Applications) > 0 {
		if batch, err = creditapplication.NewBatch(creditapplication.NewInput{TenantID: cmd.TenantID, PartyID: cmd.CustomerLeadID,
			SourceKind: creditapplication.SourceReceipt, SourceID: id.String(), AppliedOn: receivedOn, Lines: cmd.Applications,
			Author: cmd.Author, Now: now, NewID: h.newAppID}); err != nil {
			return RecordReceiptResult{}, err
		}
		in.AppliedPaise = batch.TotalPaise()
	}
	if err := receipt.CheckNew(in); err != nil {
		return RecordReceiptResult{}, err
	}
	// other modules' reads, before the transaction
	if in.Parties, err = readParties(ctx, h.parties, cmd.TenantID, cmd.CustomerLeadID, receivedOn); err != nil {
		return RecordReceiptResult{}, fmt.Errorf("orders record_receipt: %w", err)
	}
	var out RecordReceiptResult
	err = h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		if err := h.checkUnlocked(ctx, cmd, batch != nil, offset); err != nil {
			return err
		}
		if err := h.money.LockMoney(ctx, cmd.TenantID, cmd.CustomerLeadID); err != nil {
			return fmt.Errorf("lock the customer's money: %w", err)
		}
		if cmd.OrderID != "" {
			// again under P: an order cancel holds its order's lock and this customer's money lock (O then P) from its money
			// check to its commit, so a cancel this receipt queued behind is seen and the receipt never lands pending on an
			// order cancelled without it (its settlement settles only the money the person was asked about)
			o, err := h.orderAwaitsToken(ctx, cmd)
			if err != nil {
				return err
			}
			// and the advance it owes is judged again, on the rules as they stand now
			if err := requireAdvance(ctx, h.advances, o, cmd.AmountPaise); err != nil {
				return err
			}
		}
		if batch != nil {
			if err := h.checkLines(ctx, cmd, id, receivedOn, offset); err != nil {
				return err
			}
		}
		seq, err := h.numbers.Allocate(ctx, cmd.TenantID, documentnumber.KindReceipt)
		if err != nil {
			return fmt.Errorf("allocate the receipt number: %w", err)
		}
		in.NumberSeq = seq
		r, err := receipt.New(in)
		if err != nil {
			return err
		}
		// the receipt first, so its fact reaches the outbox before the applications that spend it (cause, then effect)
		if err := h.receipts.Add(ctx, r); err != nil {
			return err
		}
		if batch != nil {
			if err := h.apps.Add(ctx, batch); err != nil {
				return err
			}
		}
		out = RecordReceiptResult{ReceiptID: r.ID(), Number: r.Number()}
		return nil
	})
	return out, err
}

// orderAwaitsToken refuses, from an unlocked read before P, a token receipt for an order that is not there
// ([order.ErrNotFound]), is another customer's ([creditapplication.ErrNotSameParty]; a customer never changes) or is
// not waiting for its token ([order.ErrNotAwaitingToken]). The state can move after the read: the order decides under
// its own lock when the receipt reaches it, and refuses then (the token saga), so this read only spares a receipt the
// order would refuse at once. It takes no lock and waits for none.
func (h RecordReceiptHandler) orderAwaitsToken(ctx context.Context, cmd RecordReceiptCommand) (*order.Order, error) {
	o, err := h.orders.GetByID(ctx, cmd.TenantID, order.ID(cmd.OrderID))
	if err != nil {
		return nil, fmt.Errorf("read the token's order: %w", err)
	}
	if o.CustomerLeadID().String() != cmd.CustomerLeadID {
		return nil, fmt.Errorf("%w: the order belongs to another customer", creditapplication.ErrNotSameParty)
	}
	if o.State() != order.StateQuotationApproved {
		return nil, fmt.Errorf("%w: the order is %s", order.ErrNotAwaitingToken, o.State())
	}
	return o, nil
}

// checkLines reads the named bills under P and checks the applications against them, the new receipt's amount the
// credit they may take.
func (h RecordReceiptHandler) checkLines(ctx context.Context, cmd RecordReceiptCommand, id receipt.ID, receivedOn time.Time, offset int) error {
	balances, err := h.balances.Balances(ctx, cmd.TenantID, offset, lineRefs(cmd.Applications))
	if err != nil {
		return fmt.Errorf("read the balances: %w", err)
	}
	src := creditapplication.Source{Kind: creditapplication.SourceReceipt, ID: id.String(), PartyID: cmd.CustomerLeadID, DocumentDate: receivedOn,
		CreditPaise: cmd.AmountPaise}
	return creditapplication.CheckLines(src, cmd.CustomerLeadID, balances, cmd.Applications, receivedOn)
}

// checkUnlocked is the refusals of the unlocked reads before P: a token receipt's order ([RecordReceiptHandler.orderAwaitsToken])
// and, when the receipt is applied at entry, its bills' customer ([targetsOfParty]).
func (h RecordReceiptHandler) checkUnlocked(ctx context.Context, cmd RecordReceiptCommand, applied bool, offset int) error {
	if cmd.OrderID != "" {
		o, err := h.orderAwaitsToken(ctx, cmd)
		if err != nil {
			return err
		}
		if err := requireAdvance(ctx, h.advances, o, cmd.AmountPaise); err != nil {
			return err
		}
	}
	if !applied {
		return nil
	}
	seen, err := h.balances.Balances(ctx, cmd.TenantID, offset, lineRefs(cmd.Applications))
	if err != nil {
		return fmt.Errorf("read the bills' customers: %w", err)
	}
	return targetsOfParty(seen, cmd.CustomerLeadID, cmd.Applications)
}
