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
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockrequest"
	"github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
)

// ReleaseOrderStockCommand returns an order's outstanding reserved stock to
// available — the cancellation compensation (ADR 0063 §4). State-agnostic: it
// releases whatever the ledger still shows held, so a cancel BEFORE pack
// releases the hold while a cancel AFTER consumption (ledger already zero)
// no-ops cleanly.
type ReleaseOrderStockCommand struct {
	TenantID tenancy.ID
	OrderID  string
	// ReservationRequestID is the confirm's reserve, voided if it has not run yet (uuid.Nil for none).
	ReservationRequestID uuid.UUID
	ActorMembershipID    memberid.ID
	Reason               string
}

// ReleaseOrderStockResult reports whether anything was released and across how
// many batches. Released=false is the idempotent no-op (nothing outstanding).
type ReleaseOrderStockResult struct {
	Released   bool
	BatchCount int
}

// ReleaseOrderStockHandler releases an order's reservation across all holding
// batches in one tx.
//
// arch-test:idempotency-via-outstanding-ledger — a re-delivered cancel sees an
// empty outstanding set (the prior release zeroed it) and no-ops.
type ReleaseOrderStockHandler struct {
	uow           pg.UnitOfWork
	batches       batch.Repository
	movements     stockmovement.Repository
	ledger        ReservationLedger
	requests      stockrequest.Repository
	now           func() time.Time
	newMovementID func() stockmovement.ID
}

// NewReleaseOrderStockHandler wires the handler. newMovementID required;
// .
func NewReleaseOrderStockHandler(uow pg.UnitOfWork, batches batch.Repository, movements stockmovement.Repository, ledger ReservationLedger, requests stockrequest.Repository, now func() time.Time, newMovementID func() stockmovement.ID) ReleaseOrderStockHandler {
	if newMovementID == nil {
		panic("command: NewReleaseOrderStockHandler newMovementID required")
	}
	if now == nil {
		panic("command: NewReleaseOrderStockHandler now required")
	}
	if requests == nil {
		panic("command: NewReleaseOrderStockHandler requests required")
	}
	return ReleaseOrderStockHandler{
		uow: uow, batches: batches, movements: movements, ledger: ledger,
		requests: requests, now: now, newMovementID: newMovementID,
	}
}

// Handle releases the order's outstanding reservation.
func (h ReleaseOrderStockHandler) Handle(ctx context.Context, cmd ReleaseOrderStockCommand) (ReleaseOrderStockResult, error) {
	if cmd.TenantID.IsZero() {
		return ReleaseOrderStockResult{}, fmt.Errorf("%w: tenant id required", batch.ErrInvalid)
	}
	if cmd.OrderID == "" {
		return ReleaseOrderStockResult{}, fmt.Errorf("%w: order id required", batch.ErrInvalid)
	}
	step := releaseStep{batches: h.batches, movements: h.movements, ledger: h.ledger, now: h.now, newMovementID: h.newMovementID}
	var released int
	err := h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		if err := voidReservation(ctx, h.requests, cmd.TenantID, cmd.ReservationRequestID, cmd.OrderID, cmd.ActorMembershipID, h.now()); err != nil {
			return fmt.Errorf("release order stock: %w", err)
		}
		var rerr error
		released, rerr = step.release(ctx, cmd.TenantID, cmd.OrderID, cmd.ActorMembershipID, cmd.Reason)
		return rerr
	})
	if err != nil {
		return ReleaseOrderStockResult{}, err
	}
	if released == 0 {
		return ReleaseOrderStockResult{}, nil
	}
	return ReleaseOrderStockResult{Released: true, BatchCount: released}, nil
}

// releaseStep returns what an order still holds to available, inside the caller's transaction: the cancel's release
// and the reopen's share it.
type releaseStep struct {
	batches       batch.Repository
	movements     stockmovement.Repository
	ledger        ReservationLedger
	now           func() time.Time
	newMovementID func() stockmovement.ID
}

// release drains the order's outstanding hold and reports across how many batches (0: nothing was held).
func (s releaseStep) release(ctx context.Context, tenantID tenancy.ID, orderID string, actor memberid.ID, why string) (int, error) {
	now := s.now()
	ref := orderID
	reason := truncateReason(fmt.Sprintf("order release: %s: %s", orderID, why))
	// Lock the batches, THEN read the hold: see lockedOrderHold.
	held, err := lockedOrderHold(ctx, s.batches, s.ledger, tenantID, orderID)
	if err != nil {
		return 0, fmt.Errorf("release order stock: %w", err)
	}
	for _, o := range held {
		var onHandAfter int64
		updErr := s.batches.UpdateByID(ctx, tenantID, o.BatchID, func(b *batch.Batch) (bool, error) {
			if merr := b.ApplyMovement(batch.MovementRelease, o.Quantity, now, now); merr != nil {
				return false, merr
			}
			onHandAfter = b.QuantityOnHand()
			return true, nil
		})
		if updErr != nil {
			return 0, fmt.Errorf("release order stock: release batch %s: %w", o.BatchID, updErr)
		}
		m, merr := stockmovement.New(s.newMovementID(), stockmovement.Spec{
			BatchID:             o.BatchID,
			ProductID:           o.ProductID,
			TenantID:            tenantID,
			Type:                batch.MovementRelease,
			Quantity:            o.Quantity,
			QuantityOnHandAfter: onHandAfter,
			Reason:              reason,
			ActorMembershipID:   actor,
			SourceReference:     &ref,
		}, now)
		if merr != nil {
			return 0, fmt.Errorf("release order stock: construct movement: %w", merr)
		}
		if aerr := s.movements.Add(ctx, m); aerr != nil {
			return 0, fmt.Errorf("release order stock: persist movement: %w", aerr)
		}
	}
	return len(held), nil
}

// ----- ReleaseReopenedOrderStock ---------------------------------------------

// ReleaseReopenedOrderStockCommand is an order sent back to quotation (orders.order_reopened.v1): release what it still
// holds under ReleaseRequestID, and void ReservationRequestID (the confirm's reserve; uuid.Nil for none) if it has not
// run yet. Actor reopened the order.
type ReleaseReopenedOrderStockCommand struct {
	TenantID             tenancy.ID
	OrderID              uuid.UUID
	ReleaseRequestID     uuid.UUID
	ReservationRequestID uuid.UUID
	Actor                memberid.ID
}

// ReleaseReopenedOrderStockHandler releases an order sent back to quotation once per release request and answers
// [integrationevents.OrderStockReleasedV1]. In the same transaction it decides the confirm's reservation request when
// nothing has (F6): an order_reservation row refused order_reopened, so the reserve, reaching Inventory after the reopen
// (the two events reach different handlers with no order between them), finds it decided and moves nothing. A release is
// never refused: nothing held is answered with batch_count 0.
//
// arch-test:idempotency-via-dedup-ledger — the release request id is kept in inventory.stock_requests in the same
// transaction as the release, the void and the reply; a redelivery is answered again from the row.
type ReleaseReopenedOrderStockHandler struct {
	host requestHost
	step releaseStep
}

// NewReleaseReopenedOrderStockHandler wires the handler. Every argument is required.
func NewReleaseReopenedOrderStockHandler(uow pg.TenantUnitOfWork, requests stockrequest.Repository, batches batch.Repository, movements stockmovement.Repository,
	ledger ReservationLedger, outbox OutboxEnqueuer, now func() time.Time, newMovementID func() stockmovement.ID,
) ReleaseReopenedOrderStockHandler {
	if batches == nil || movements == nil || ledger == nil || newMovementID == nil {
		panic("command: NewReleaseReopenedOrderStockHandler requires the batches, the movements, the ledger and a movement id factory")
	}
	return ReleaseReopenedOrderStockHandler{host: newRequestHost(uow, requests, outbox, now),
		step: releaseStep{batches: batches, movements: movements, ledger: ledger, now: now, newMovementID: newMovementID}}
}

// Handle decides the release once and answers it.
func (h ReleaseReopenedOrderStockHandler) Handle(ctx context.Context, cmd ReleaseReopenedOrderStockCommand) error {
	if cmd.OrderID == uuid.Nil {
		return fmt.Errorf("%w: order id required", batch.ErrInvalid)
	}
	orderID := cmd.OrderID.String()
	req := requestOf{tenantID: cmd.TenantID, id: cmd.ReleaseRequestID, kind: stockrequest.KindOrderRelease, sourceID: orderID, actor: cmd.Actor}
	return h.host.run(ctx, req, func(ctx context.Context) (decision, error) {
		if err := voidReservation(ctx, h.host.requests, cmd.TenantID, cmd.ReservationRequestID, orderID, cmd.Actor, h.host.now()); err != nil {
			return decision{}, fmt.Errorf("release reopened order stock: %w", err)
		}
		released, err := h.step.release(ctx, cmd.TenantID, orderID, cmd.Actor, "the order went back to quotation")
		if err != nil {
			return decision{}, err
		}
		tid, at := h.host.stamp(cmd.TenantID)
		return decision{answer: integrationevents.OrderStockReleasedV1{OrderID: cmd.OrderID, ReleaseRequestID: cmd.ReleaseRequestID,
			BatchCount: released, TenantIDClaim: tid, OccurredAtUTC: at}}, nil
	})
}

// voidReservation decides the confirm's reservation request as refused order_reopened (the order left confirmed: a
// reopen or a cancel) when nothing has decided it. Its key is the request id: a reserve committing meanwhile conflicts
// with it, and the delivery retries, finds the reserve done and releases its hold.
func voidReservation(ctx context.Context, requests stockrequest.Repository, tenantID tenancy.ID, requestID uuid.UUID, orderID string, actor memberid.ID, now time.Time) error {
	if requestID == uuid.Nil {
		return nil
	}
	id := stockrequest.ID(requestID.String())
	_, err := requests.GetByID(ctx, tenantID, id)
	switch {
	case err == nil:
		return nil // the reserve ran (or was voided by an earlier delivery): its hold, if any, is released after this
	case !errors.Is(err, stockrequest.ErrNotFound):
		return fmt.Errorf("read the reservation: %w", err)
	}
	void, err := stockrequest.NewRefused(id, tenantID, stockrequest.KindOrderReservation, orderID, stockrequest.ReasonOrderReopened,
		emptyAnswer, actor, now)
	if err != nil {
		return err
	}
	if err := requests.Add(ctx, void); err != nil {
		return fmt.Errorf("void the reservation: %w", err)
	}
	return nil
}
