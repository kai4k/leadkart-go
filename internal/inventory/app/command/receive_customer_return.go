package command

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockrequest"
	"github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
)

// conditionSaleable is the one return condition Orders sends that goes back to free stock.
const conditionSaleable = "saleable"

// CustomerReturnLine is units of one batch a customer sent back, with the condition they came back in.
type CustomerReturnLine struct {
	BatchID   batch.ID
	Quantity  int64
	Condition string
}

// ReceiveCustomerReturnCommand is Orders' request to take the goods a credit note returns back into stock.
type ReceiveCustomerReturnCommand struct {
	TenantID     tenancy.ID
	CreditNoteID uuid.UUID
	// Number is the credit note number: the ledger rows keep it.
	Number string
	Actor  memberid.ID
	Lines  []CustomerReturnLine
}

// ReceiveCustomerReturnHandler takes each returned line into its batch: saleable units into free stock, expired or
// damaged ones (and any past their printed expiry) into quarantine. Orders has judged the lines, so nothing is
// refused; every request is answered with [integrationevents.CustomerReturnReceivedV1].
//
// Idempotent by dedup-ledger: the credit note id is the request id, kept in inventory.stock_requests in
// the same transaction as the movements.
type ReceiveCustomerReturnHandler struct {
	uow           pg.TenantUnitOfWork
	requests      stockrequest.Repository
	batches       batch.Repository
	movements     stockmovement.Repository
	outbox        OutboxEnqueuer
	now           func() time.Time
	newMovementID func() stockmovement.ID
}

// NewReceiveCustomerReturnHandler wires the handler. Every argument is required.
func NewReceiveCustomerReturnHandler(uow pg.TenantUnitOfWork, requests stockrequest.Repository, batches batch.Repository, movements stockmovement.Repository, outbox OutboxEnqueuer, now func() time.Time, newMovementID func() stockmovement.ID) ReceiveCustomerReturnHandler {
	if uow == nil || requests == nil || batches == nil || movements == nil || outbox == nil || now == nil || newMovementID == nil {
		panic("command: NewReceiveCustomerReturnHandler requires every dependency")
	}
	return ReceiveCustomerReturnHandler{uow: uow, requests: requests, batches: batches, movements: movements, outbox: outbox, now: now, newMovementID: newMovementID}
}

// Handle takes the goods in once per credit note.
func (h ReceiveCustomerReturnHandler) Handle(ctx context.Context, cmd ReceiveCustomerReturnCommand) error {
	// Batches are locked in id order, so two multi-batch requests cannot deadlock.
	lines := slices.SortedStableFunc(slices.Values(cmd.Lines), func(a, b CustomerReturnLine) int { return cmp.Compare(a.BatchID, b.BatchID) })
	return h.uow.WithinTenantTx(ctx, cmd.TenantID, func(ctx context.Context) error {
		id := stockrequest.ID(cmd.CreditNoteID.String())
		_, err := h.requests.GetByID(ctx, cmd.TenantID, id)
		switch {
		case err == nil:
			return h.answer(ctx, cmd)
		case !errors.Is(err, stockrequest.ErrNotFound):
			return fmt.Errorf("customer return: read the ledger: %w", err)
		}
		for _, l := range lines {
			if err := h.receive(ctx, cmd, l); err != nil {
				return err
			}
		}
		row, err := stockrequest.NewDone(id, cmd.TenantID, stockrequest.KindCustomerReturn, cmd.CreditNoteID.String(), []byte("{}"), cmd.Actor, h.now())
		if err != nil {
			return fmt.Errorf("customer return: %w", err)
		}
		// Two deliveries at once: the second Add conflicts, its transaction rolls back and the retry finds the row.
		if err := h.requests.Add(ctx, row); err != nil {
			return fmt.Errorf("customer return: record the request: %w", err)
		}
		return h.answer(ctx, cmd)
	})
}

// answer tells Orders the goods are back, in the transaction of the movements.
func (h ReceiveCustomerReturnHandler) answer(ctx context.Context, cmd ReceiveCustomerReturnCommand) error {
	tid, err := uuid.Parse(cmd.TenantID.String())
	if err != nil {
		return fmt.Errorf("customer return: parse the tenant id: %w", err)
	}
	err = h.outbox.EnqueueInTx(ctx, integrationevents.CustomerReturnReceivedV1{
		CreditNoteID: cmd.CreditNoteID, TenantIDClaim: tid, OccurredAtUTC: h.now().UTC(),
	})
	if err != nil {
		return fmt.Errorf("customer return: answer: %w", err)
	}
	return nil
}

func (h ReceiveCustomerReturnHandler) receive(ctx context.Context, cmd ReceiveCustomerReturnCommand, l CustomerReturnLine) error {
	now := h.now()
	var (
		loaded *batch.Batch
		kind   batch.MovementType
	)
	err := h.batches.UpdateByID(ctx, cmd.TenantID, l.BatchID, func(b *batch.Batch) (bool, error) {
		loaded, kind = b, b.ReturnMovement(l.Condition == conditionSaleable, now)
		return true, b.ApplyMovement(kind, l.Quantity, now, now)
	})
	if err != nil {
		return fmt.Errorf("customer return: batch %s: %w", l.BatchID, err)
	}
	ref := cmd.Number
	m, err := stockmovement.New(h.newMovementID(), stockmovement.Spec{
		BatchID: loaded.ID(), ProductID: loaded.ProductID(), TenantID: cmd.TenantID, Type: kind,
		Quantity: signedQuantityForType(kind, l.Quantity), QuantityOnHandAfter: loaded.QuantityOnHand(),
		Reason:            truncateReason("returned on credit note " + cmd.Number + " (" + l.Condition + ")"),
		ActorMembershipID: cmd.Actor, SourceReference: &ref,
	}, now)
	if err != nil {
		return fmt.Errorf("customer return: construct movement: %w", err)
	}
	if err := h.movements.Add(ctx, m); err != nil {
		return fmt.Errorf("customer return: persist movement: %w", err)
	}
	return nil
}
