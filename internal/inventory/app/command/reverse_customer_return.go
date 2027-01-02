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

// ReverseCustomerReturnCommand is Orders' request to take a reversed credit note's returned goods back out.
type ReverseCustomerReturnCommand struct {
	TenantID tenancy.ID
	// RequestID is the reversal attempt id: a reversal tried again is a new request.
	RequestID    uuid.UUID
	CreditNoteID uuid.UUID
	// Number names the reversal in the ledger rows.
	Number string
	Actor  memberid.ID
	Lines  []CustomerReturnLine
}

// ReverseCustomerReturnHandler takes the goods of a credit note back out of their batches, all or nothing, and
// answers [integrationevents.CustomerReturnReversedV1] or [integrationevents.CustomerReturnReversalRefusedV1].
//
// Idempotent by dedup-ledger: the request id is the reversal attempt id, kept in inventory.stock_requests in
// the same transaction as the movements and its reply.
type ReverseCustomerReturnHandler struct {
	host          requestHost
	requests      stockrequest.Repository
	batches       batch.Repository
	movements     stockmovement.Repository
	newMovementID func() stockmovement.ID
}

// NewReverseCustomerReturnHandler wires the handler. Every argument is required.
func NewReverseCustomerReturnHandler(uow pg.TenantUnitOfWork, requests stockrequest.Repository, batches batch.Repository, movements stockmovement.Repository, outbox OutboxEnqueuer, now func() time.Time, newMovementID func() stockmovement.ID) ReverseCustomerReturnHandler {
	if batches == nil || movements == nil || newMovementID == nil {
		panic("command: NewReverseCustomerReturnHandler requires every dependency")
	}
	return ReverseCustomerReturnHandler{host: newRequestHost(uow, requests, outbox, now), requests: requests, batches: batches, movements: movements, newMovementID: newMovementID}
}

// returnedUnits is what one batch holds of the note, by how it came in.
type returnedUnits struct {
	batchID           batch.ID
	free, quarantined int64
}

// Handle decides the request. A refusal is answered, never returned.
func (h ReverseCustomerReturnHandler) Handle(ctx context.Context, cmd ReverseCustomerReturnCommand) error {
	req := requestOf{tenantID: cmd.TenantID, id: cmd.RequestID, kind: stockrequest.KindCustomerReturnReversal, sourceID: cmd.CreditNoteID.String(), actor: cmd.Actor}
	return h.host.run(ctx, req, func(ctx context.Context) (decision, error) {
		tid, at := h.host.stamp(cmd.TenantID)
		received, err := h.requests.GetByID(ctx, cmd.TenantID, stockrequest.ID(cmd.CreditNoteID.String()))
		if err != nil {
			return decision{}, fmt.Errorf("reverse customer return: the note's receipt: %w", err)
		}
		// Lock the batches in id order and judge them all before the first one moves.
		lines := slices.SortedStableFunc(slices.Values(cmd.Lines), func(a, b CustomerReturnLine) int { return cmp.Compare(a.BatchID, b.BatchID) })
		var units []returnedUnits
		for _, l := range lines {
			if len(units) == 0 || units[len(units)-1].batchID != l.BatchID {
				units = append(units, returnedUnits{batchID: l.BatchID})
			}
		}
		refused := integrationevents.CustomerReturnReversalRefusedV1{RequestID: cmd.RequestID, CreditNoteID: cmd.CreditNoteID, TenantIDClaim: tid, OccurredAtUTC: at}
		for i := range units {
			u := &units[i]
			err := h.batches.UpdateByID(ctx, cmd.TenantID, u.batchID, func(b *batch.Batch) (bool, error) {
				for _, l := range lines {
					if l.BatchID != u.batchID {
						continue
					}
					// How the units came in was decided by the batch's expiry when they arrived.
					if b.ReturnMovement(l.Condition == conditionSaleable, received.DecidedAt()) == batch.MovementCustomerReturn {
						u.free += l.Quantity
					} else {
						u.quarantined += l.Quantity
					}
				}
				if short := max(u.free-b.AvailableQuantity(), u.quarantined-b.QuantityQuarantined()); short > 0 {
					refused.Reason, refused.BatchNumber, refused.ShortQty = string(stockrequest.ReasonStockMoved), b.BatchNumber(), short
				}
				return false, nil
			})
			switch {
			case errors.Is(err, batch.ErrNotFound):
				refused.Reason = string(stockrequest.ReasonBatchNotFound)
			case err != nil:
				return decision{}, fmt.Errorf("reverse customer return: lock batch %s: %w", u.batchID, err)
			}
			if refused.Reason != "" {
				return decision{reason: stockrequest.Reason(refused.Reason), answer: refused}, nil
			}
		}
		for _, u := range units {
			if err := h.takeBack(ctx, cmd, u.batchID, batch.MovementCustomerReturnReversal, u.free); err != nil {
				return decision{}, err
			}
			if err := h.takeBack(ctx, cmd, u.batchID, batch.MovementCustomerReturnQuarantineReversal, u.quarantined); err != nil {
				return decision{}, err
			}
		}
		return decision{answer: integrationevents.CustomerReturnReversedV1{RequestID: cmd.RequestID, CreditNoteID: cmd.CreditNoteID, TenantIDClaim: tid, OccurredAtUTC: at}}, nil
	})
}

func (h ReverseCustomerReturnHandler) takeBack(ctx context.Context, cmd ReverseCustomerReturnCommand, id batch.ID, kind batch.MovementType, quantity int64) error {
	if quantity == 0 {
		return nil
	}
	now := h.host.now()
	var loaded *batch.Batch
	err := h.batches.UpdateByID(ctx, cmd.TenantID, id, func(b *batch.Batch) (bool, error) {
		loaded = b
		return true, b.ApplyMovement(kind, quantity, now, now)
	})
	if err != nil {
		return fmt.Errorf("reverse customer return: batch %s: %w", id, err)
	}
	ref := cmd.Number
	m, err := stockmovement.New(h.newMovementID(), stockmovement.Spec{
		BatchID: loaded.ID(), ProductID: loaded.ProductID(), TenantID: cmd.TenantID, Type: kind,
		Quantity: signedQuantityForType(kind, quantity), QuantityOnHandAfter: loaded.QuantityOnHand(),
		Reason: truncateReason("credit note reversed: " + cmd.Number), ActorMembershipID: cmd.Actor, SourceReference: &ref,
	}, now)
	if err != nil {
		return fmt.Errorf("reverse customer return: construct movement: %w", err)
	}
	if err := h.movements.Add(ctx, m); err != nil {
		return fmt.Errorf("reverse customer return: persist movement: %w", err)
	}
	return nil
}
