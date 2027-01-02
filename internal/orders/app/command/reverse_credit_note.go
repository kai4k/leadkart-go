package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/openingreceivable"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// ErrSuperAdminRequired refuses anyone else: a note on an opening bill was priced from typed figures.
var ErrSuperAdminRequired = errors.New("orders: only a SuperAdmin reverses an opening bill's credit note")

// ReverseCreditNoteCommand takes back a wrong credit note with a customer debit note.
type ReverseCreditNoteCommand struct {
	TenantID     tenancy.ID
	CreditNoteID creditnote.ID
	Reason       string
	ReversedBy   memberid.ID
	SuperAdmin   bool
	// ReversedByOperatorPersonID is LeadKart's operator person when staff reversed, else "".
	ReversedByOperatorPersonID string
}

// ReverseCreditNoteResult is the debit note, or Waiting when the returned goods must first leave stock.
type ReverseCreditNoteResult struct {
	DebitNoteID   creditnote.ID
	NumberDisplay string
	Waiting       bool
}

// ReverseCreditNoteDeps are what a reversal reads and writes with; Notes is what the debit note is issued with.
type ReverseCreditNoteDeps struct {
	UOW      pg.UnitOfWork
	Money    MoneyLocker
	Restocks creditnote.RestockRepository
	Openings openingreceivable.Repository
	// Orders answers whether an invoice's order has been cancelled.
	Orders order.Repository
	Notes  MintCreditNoteDeps
	// NewRequestID names one attempt to take a note's goods out again.
	NewRequestID func() string
}

func (d ReverseCreditNoteDeps) check() {
	n := d.Notes
	if d.UOW == nil || d.Money == nil || d.Restocks == nil || d.Openings == nil || d.Orders == nil || d.NewRequestID == nil || n.CreditNotes == nil || n.Invoices == nil ||
		n.Allocator == nil || n.Now == nil || n.NewCreditNoteID == nil || n.Events == nil {
		panic("command: every dependency of a credit note reversal is required")
	}
}

// noteOnBill is a credit note with the customer whose money it moves; none of it ever changes.
type noteOnBill struct {
	note                       *creditnote.CreditNote
	leadID, invoiceID, orderID string
}

func (d ReverseCreditNoteDeps) load(ctx context.Context, tenantID tenancy.ID, id creditnote.ID) (noteOnBill, error) {
	n, err := d.Notes.CreditNotes.GetByID(ctx, tenantID, id)
	if err != nil {
		return noteOnBill{}, fmt.Errorf("load the credit note: %w", err)
	}
	if n.InvoiceID() == "" {
		bill, err := d.Openings.GetByID(ctx, tenantID, n.OpeningReceivableID())
		if err != nil {
			return noteOnBill{}, fmt.Errorf("load the opening bill: %w", err)
		}
		return noteOnBill{note: n, leadID: bill.CustomerLeadID()}, nil
	}
	inv, err := d.Notes.Invoices.GetByID(ctx, tenantID, n.InvoiceID())
	if err != nil {
		return noteOnBill{}, fmt.Errorf("load invoice: %w", err)
	}
	return noteOnBill{note: n, leadID: inv.Buyer().LeadID, invoiceID: inv.ID().String(), orderID: inv.OrderID().String()}, nil
}

// locked runs fn in one transaction that holds the customer's money lock.
func (d ReverseCreditNoteDeps) locked(ctx context.Context, tenantID tenancy.ID, leadID string, fn func(context.Context) error) error {
	return d.UOW.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		if err := d.Money.LockMoney(ctx, tenantID, leadID); err != nil {
			return fmt.Errorf("lock the customer's money: %w", err)
		}
		return fn(ctx)
	})
}

func (d ReverseCreditNoteDeps) reversed(ctx context.Context, n *creditnote.CreditNote) (bool, error) {
	var notes []*creditnote.CreditNote
	var err error
	if n.InvoiceID() == "" {
		notes, err = d.Notes.CreditNotes.ListByOpeningReceivable(ctx, n.TenantID(), n.OpeningReceivableID())
	} else {
		notes, err = d.Notes.CreditNotes.ListByInvoice(ctx, n.TenantID(), n.InvoiceID())
	}
	if err != nil {
		return false, fmt.Errorf("list notes: %w", err)
	}
	return creditnote.IsReversed(notes, n.ID()), nil
}

// checkBillStands refuses the note of a cancelled order or opening bill, under the money lock its cancel takes too. A
// cancel cannot overtake a waiting reversal: that one took goods back, so its order is dispatched, which nothing cancels.
func (d ReverseCreditNoteDeps) checkBillStands(ctx context.Context, on noteOnBill) error {
	var cancelled bool
	if on.orderID == "" {
		bill, err := d.Openings.GetByID(ctx, on.note.TenantID(), on.note.OpeningReceivableID())
		if err != nil {
			return fmt.Errorf("load the opening bill: %w", err)
		}
		cancelled = !bill.CancelledAt().IsZero()
	} else {
		o, err := d.Orders.GetByID(ctx, on.note.TenantID(), order.ID(on.orderID))
		if err != nil {
			return fmt.Errorf("load the invoice's order: %w", err)
		}
		cancelled = o.State() == order.StateCancelled
	}
	if cancelled {
		return fmt.Errorf("%w: its bill is cancelled", creditnote.ErrNotReversible)
	}
	return nil
}

// issue numbers and stores the debit note of on.note, inside the locked transaction.
func (d ReverseCreditNoteDeps) issue(ctx context.Context, on noteOnBill, by memberid.ID, reason, operatorPersonID string) (*creditnote.CreditNote, error) {
	now := d.Notes.Now().UTC()
	num, err := d.Notes.Allocator.Allocate(ctx, on.note.TenantID(), now, invoicenumber.KindDebitNote)
	if err != nil {
		return nil, fmt.Errorf("allocate number: %w", err)
	}
	debit, err := creditnote.NewReversal(on.note, creditnote.ReversalInput{
		ID: d.Notes.NewCreditNoteID(), Number: num, Reason: reason, IssuedAt: now, IssuedByMembership: by,
	})
	if err != nil {
		return nil, err
	}
	if err := d.Notes.CreditNotes.Add(ctx, debit); err != nil {
		return nil, fmt.Errorf("add debit note: %w", err)
	}
	ev, err := creditNoteIssued(debit, on.leadID, on.invoiceID, on.orderID, operatorPersonID)
	if err != nil {
		return nil, err
	}
	if err := d.Notes.Events.EnqueueInTx(ctx, ev); err != nil {
		return nil, fmt.Errorf("enqueue debit note issued: %w", err)
	}
	return debit, nil
}

// ReverseCreditNoteHandler reverses a credit note once. A note that only moved money is reversed at once; one that took
// goods back first asks Inventory to take them out again, and [FinishCreditNoteReversalHandler] issues the debit note.
type ReverseCreditNoteHandler struct{ d ReverseCreditNoteDeps }

// NewReverseCreditNoteHandler wires the handler; every dependency is required.
func NewReverseCreditNoteHandler(d ReverseCreditNoteDeps) ReverseCreditNoteHandler {
	d.check()
	return ReverseCreditNoteHandler{d: d}
}

// Handle refuses [creditnote.ErrNotReversible], [creditnote.ErrAlreadyReversed], [creditnote.ErrRestockPending],
// [creditnote.ErrReversalPending] and [ErrSuperAdminRequired].
func (h ReverseCreditNoteHandler) Handle(ctx context.Context, cmd ReverseCreditNoteCommand) (ReverseCreditNoteResult, error) {
	res, err := h.reverse(ctx, cmd)
	if err != nil {
		return ReverseCreditNoteResult{}, fmt.Errorf("orders reverse_credit_note: %w", err)
	}
	return res, nil
}

func (h ReverseCreditNoteHandler) reverse(ctx context.Context, cmd ReverseCreditNoteCommand) (ReverseCreditNoteResult, error) {
	var res ReverseCreditNoteResult
	// checked before the goods are asked for: their leaving stock cannot be undone by a late refusal
	reason, err := creditnote.CheckReversalReason(cmd.Reason)
	if err != nil {
		return res, err
	}
	cmd.Reason = reason
	on, err := h.d.load(ctx, cmd.TenantID, cmd.CreditNoteID)
	if err != nil {
		return res, err
	}
	if on.note.Kind() != invoicenumber.KindCreditNote {
		return res, creditnote.ErrNotReversible
	}
	if on.invoiceID == "" && !cmd.SuperAdmin {
		return res, ErrSuperAdminRequired
	}
	err = h.d.locked(ctx, cmd.TenantID, on.leadID, func(ctx context.Context) error {
		if err := h.d.checkBillStands(ctx, on); err != nil {
			return err
		}
		done, err := h.d.reversed(ctx, on.note)
		if err != nil {
			return err
		}
		if done {
			return creditnote.ErrAlreadyReversed
		}
		if on.note.Restock() != nil {
			res.Waiting = true
			return h.askForTheGoods(ctx, cmd, on.note)
		}
		debit, err := h.d.issue(ctx, on, cmd.ReversedBy, cmd.Reason, cmd.ReversedByOperatorPersonID)
		if err != nil {
			return err
		}
		res.DebitNoteID, res.NumberDisplay = debit.ID(), debit.Number().String()
		return nil
	})
	return res, err
}

func (h ReverseCreditNoteHandler) askForTheGoods(ctx context.Context, cmd ReverseCreditNoteCommand, n *creditnote.CreditNote) error {
	requestID, now := h.d.NewRequestID(), h.d.Notes.Now().UTC()
	err := h.d.Restocks.UpdateByID(ctx, cmd.TenantID, cmd.CreditNoteID, func(r *creditnote.Restock) (bool, error) {
		err := r.RequestReversal(creditnote.Reversal{
			RequestID: requestID, RequestedBy: cmd.ReversedBy, OperatorPersonID: cmd.ReversedByOperatorPersonID,
			Reason: cmd.Reason, RequestedAt: now,
		})
		return err == nil, err
	})
	if err != nil {
		return err
	}
	return enqueueSalesReturnReversal(ctx, h.d.Notes.Events, n, requestID, cmd.ReversedBy, now)
}

// enqueueSalesReturnReversal asks Inventory to take a note's goods out again, as one attempt.
func enqueueSalesReturnReversal(ctx context.Context, events OutboxEnqueuer, n *creditnote.CreditNote, requestID string, by memberid.ID, at time.Time) error {
	tid, err := uuid.Parse(n.TenantID().String())
	if err != nil {
		return fmt.Errorf("parse the tenant id: %w", err)
	}
	err = events.EnqueueInTx(ctx, integrationevents.SalesReturnReversalRequestedV1{
		TenantIDClaim: tid, RequestID: requestID, CreditNoteID: n.ID().String(), Number: n.Number().String(),
		Lines: salesReturnLines(n), RequestedByMembershipID: by.String(), OccurredAtUTC: at,
	})
	if err != nil {
		return fmt.Errorf("enqueue sales return reversal requested: %w", err)
	}
	return nil
}

// CreditNoteReversalAnswerCommand is Inventory's answer to one attempt to take a note's goods out again.
type CreditNoteReversalAnswerCommand struct {
	TenantID     tenancy.ID
	CreditNoteID creditnote.ID
	RequestID    string
	// Refusal is Inventory's reason code; empty when the goods left stock.
	Refusal string
}

// FinishCreditNoteReversalHandler issues the debit note once the goods are out. A redelivered answer, or one to an
// earlier attempt, finds no such request waiting and does nothing.
type FinishCreditNoteReversalHandler struct{ d ReverseCreditNoteDeps }

// NewFinishCreditNoteReversalHandler wires the handler; every dependency is required.
func NewFinishCreditNoteReversalHandler(d ReverseCreditNoteDeps) FinishCreditNoteReversalHandler {
	d.check()
	return FinishCreditNoteReversalHandler{d: d}
}

// Handle records the answer.
func (h FinishCreditNoteReversalHandler) Handle(ctx context.Context, cmd CreditNoteReversalAnswerCommand) error {
	on, err := h.d.load(ctx, cmd.TenantID, cmd.CreditNoteID)
	if err == nil {
		err = h.d.locked(ctx, cmd.TenantID, on.leadID, func(ctx context.Context) error {
			var asked creditnote.Reversal
			var waiting bool
			err := h.d.Restocks.UpdateByID(ctx, cmd.TenantID, cmd.CreditNoteID, func(r *creditnote.Restock) (bool, error) {
				asked = r.Reversal()
				waiting = r.FinishReversal(cmd.RequestID)
				return waiting, nil
			})
			if err != nil || !waiting {
				return err
			}
			_, err = h.d.issue(ctx, on, asked.RequestedBy, asked.Reason, asked.OperatorPersonID)
			return err
		})
	}
	if err != nil {
		return fmt.Errorf("orders finish_credit_note_reversal: %w", err)
	}
	return nil
}

// RefuseCreditNoteReversalHandler records that Inventory kept the goods, so the note stands and may be reversed again.
type RefuseCreditNoteReversalHandler struct{ restocks creditnote.RestockRepository }

// NewRefuseCreditNoteReversalHandler wires the handler.
func NewRefuseCreditNoteReversalHandler(restocks creditnote.RestockRepository) RefuseCreditNoteReversalHandler {
	if restocks == nil {
		panic("command: NewRefuseCreditNoteReversalHandler requires the restocks")
	}
	return RefuseCreditNoteReversalHandler{restocks: restocks}
}

// Handle records the refusal; a redelivered one changes nothing.
func (h RefuseCreditNoteReversalHandler) Handle(ctx context.Context, cmd CreditNoteReversalAnswerCommand) error {
	err := h.restocks.UpdateByID(ctx, cmd.TenantID, cmd.CreditNoteID, func(r *creditnote.Restock) (bool, error) {
		return r.RefuseReversal(cmd.RequestID, cmd.Refusal), nil
	})
	if err != nil {
		return fmt.Errorf("orders refuse_credit_note_reversal: %w", err)
	}
	return nil
}
