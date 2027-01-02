package command

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// ReversalWaitCommand names a credit note whose reversal waits for Inventory, and who acts on the wait.
type ReversalWaitCommand struct {
	TenantID     tenancy.ID
	CreditNoteID creditnote.ID
	By           memberid.ID
}

// reversalWait is what acting on a waiting reversal reads and writes with.
type reversalWait struct {
	uow      pg.UnitOfWork
	restocks creditnote.RestockRepository
	notes    creditnote.Repository
	events   OutboxEnqueuer
	now      func() time.Time
}

func newReversalWait(uow pg.UnitOfWork, restocks creditnote.RestockRepository, notes creditnote.Repository, events OutboxEnqueuer, now func() time.Time) reversalWait {
	if uow == nil || restocks == nil || notes == nil || events == nil || now == nil {
		panic("command: every dependency of a waiting reversal is required")
	}
	return reversalWait{uow: uow, restocks: restocks, notes: notes, events: events, now: now}
}

// act runs fn on the note's waiting request, in the transaction that holds its row. A note that waits for nothing is
// [ErrNothingPending].
func (w reversalWait) act(ctx context.Context, cmd ReversalWaitCommand, fn func(context.Context, *creditnote.CreditNote, *creditnote.Restock) (bool, error)) error {
	// the note never changes, so it is read before the transaction
	n, err := w.notes.GetByID(ctx, cmd.TenantID, cmd.CreditNoteID)
	if err != nil {
		return err
	}
	if n.Restock() == nil {
		return ErrNothingPending
	}
	return w.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		return w.restocks.UpdateByID(ctx, cmd.TenantID, cmd.CreditNoteID, func(r *creditnote.Restock) (bool, error) {
			if !r.Reversal().Waiting() {
				return false, ErrNothingPending
			}
			return fn(ctx, n, r)
		})
	})
}

// ResendCreditNoteReversalHandler is "Try again" of a reversal Inventory has not answered: the same attempt is asked
// again, so goods already taken out are not taken twice.
type ResendCreditNoteReversalHandler struct{ w reversalWait }

// NewResendCreditNoteReversalHandler wires the handler; every dependency is required.
func NewResendCreditNoteReversalHandler(uow pg.UnitOfWork, restocks creditnote.RestockRepository, notes creditnote.Repository, events OutboxEnqueuer, now func() time.Time) ResendCreditNoteReversalHandler {
	return ResendCreditNoteReversalHandler{w: newReversalWait(uow, restocks, notes, events, now)}
}

// Handle asks again.
func (h ResendCreditNoteReversalHandler) Handle(ctx context.Context, cmd ReversalWaitCommand) error {
	err := h.w.act(ctx, cmd, func(ctx context.Context, n *creditnote.CreditNote, r *creditnote.Restock) (bool, error) {
		now := h.w.now().UTC()
		if err := r.ResendReversal(now); err != nil {
			return false, err
		}
		asked := r.Reversal()
		return true, enqueueSalesReturnReversal(ctx, h.w.events, n, asked.RequestID, asked.RequestedBy, now)
	})
	if err != nil {
		return fmt.Errorf("orders resend_credit_note_reversal: %w", err)
	}
	return nil
}

// AbandonCreditNoteReversalHandler stops waiting. Inventory's ledger stays the arbiter: it refuses an undecided attempt
// as abandoned, so the note stands, and repeats the answer of a decided one.
type AbandonCreditNoteReversalHandler struct{ w reversalWait }

// NewAbandonCreditNoteReversalHandler wires the handler; every dependency is required.
func NewAbandonCreditNoteReversalHandler(uow pg.UnitOfWork, restocks creditnote.RestockRepository, notes creditnote.Repository, events OutboxEnqueuer, now func() time.Time) AbandonCreditNoteReversalHandler {
	return AbandonCreditNoteReversalHandler{w: newReversalWait(uow, restocks, notes, events, now)}
}

// Handle tells Inventory.
func (h AbandonCreditNoteReversalHandler) Handle(ctx context.Context, cmd ReversalWaitCommand) error {
	err := h.w.act(ctx, cmd, func(ctx context.Context, n *creditnote.CreditNote, r *creditnote.Restock) (bool, error) {
		tid, err := uuid.Parse(cmd.TenantID.String())
		if err != nil {
			return false, fmt.Errorf("parse the tenant id: %w", err)
		}
		err = h.w.events.EnqueueInTx(ctx, integrationevents.SalesReturnReversalAbandonedV1{
			TenantIDClaim: tid, RequestID: r.Reversal().RequestID, CreditNoteID: n.ID().String(),
			AbandonedByMembershipID: cmd.By.String(), OccurredAtUTC: h.w.now().UTC(),
		})
		if err != nil {
			return false, fmt.Errorf("enqueue sales return reversal abandoned: %w", err)
		}
		return false, nil
	})
	if err != nil {
		return fmt.Errorf("orders abandon_credit_note_reversal: %w", err)
	}
	return nil
}
