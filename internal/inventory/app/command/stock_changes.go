package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockchange"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
)

// RequestStockChangeCommand asks to write stock off or adjust it. Nothing moves yet.
type RequestStockChangeCommand struct {
	TenantID  tenancy.ID
	ActorID   memberid.ID
	BatchID   batch.ID
	Type      batch.MovementType
	Direction batch.Direction
	Quantity  int64
	Reason    string
	// TargetBatchID is set for a re-batch only.
	TargetBatchID batch.ID
}

// RequestStockChangeHandler records a request for another member to decide.
type RequestStockChangeHandler struct {
	batches batch.Repository
	changes stockchange.Repository
	now     func() time.Time
	newID   func() stockchange.ID
}

// NewRequestStockChangeHandler wires the handler.
func NewRequestStockChangeHandler(batches batch.Repository, changes stockchange.Repository, now func() time.Time, newID func() stockchange.ID) RequestStockChangeHandler {
	if batches == nil || changes == nil || now == nil || newID == nil {
		panic("command: NewRequestStockChangeHandler needs batches, requests, clock and id factory")
	}
	return RequestStockChangeHandler{batches: batches, changes: changes, now: now, newID: newID}
}

// Handle records the request and returns its id, or [batch.ErrNotFound].
func (h RequestStockChangeHandler) Handle(ctx context.Context, cmd RequestStockChangeCommand) (stockchange.ID, error) {
	c, err := stockchange.New(stockchange.Snapshot{
		ID: h.newID(), TenantID: cmd.TenantID, BatchID: cmd.BatchID, Type: cmd.Type, Direction: cmd.Direction,
		Quantity: cmd.Quantity, Reason: cmd.Reason, RequestedBy: cmd.ActorID, TargetBatchID: cmd.TargetBatchID,
	}, h.now())
	if err != nil {
		return "", err
	}
	source, err := h.batches.GetByID(ctx, cmd.TenantID, cmd.BatchID)
	if err != nil {
		return "", fmt.Errorf("request stock change: %w", err)
	}
	if cmd.TargetBatchID != "" {
		target, err := h.batches.GetByID(ctx, cmd.TenantID, cmd.TargetBatchID)
		if err != nil {
			return "", fmt.Errorf("request stock change: target: %w", err)
		}
		if target.ProductID() != source.ProductID() {
			return "", stockchange.ErrNotSameProduct
		}
	}
	if err := h.changes.Add(ctx, c); err != nil {
		return "", fmt.Errorf("request stock change: %w", err)
	}
	return c.ID(), nil
}

// StockChangeDecision is what a member does with a pending request.
type StockChangeDecision int

// The three decisions.
const (
	ApproveStockChange StockChangeDecision = iota + 1
	RejectStockChange
	WithdrawStockChange
)

// DecideStockChangeCommand names a pending request, who acts on it and how. Reason is for a rejection.
type DecideStockChangeCommand struct {
	TenantID tenancy.ID
	ActorID  memberid.ID
	ID       stockchange.ID
	Decision StockChangeDecision
	Reason   string
}

// DecideStockChangeHandler approves, rejects or withdraws a request.
type DecideStockChangeHandler struct {
	uow           pg.UnitOfWork
	changes       stockchange.Repository
	batches       batch.Repository
	movements     stockmovement.Repository
	policy        PolicyReader
	now           func() time.Time
	newMovementID func() stockmovement.ID
}

// NewDecideStockChangeHandler wires the handler.
func NewDecideStockChangeHandler(uow pg.UnitOfWork, changes stockchange.Repository, batches batch.Repository, movements stockmovement.Repository, policy PolicyReader, now func() time.Time, newMovementID func() stockmovement.ID) DecideStockChangeHandler {
	if uow == nil || changes == nil || batches == nil || movements == nil || policy == nil || now == nil || newMovementID == nil {
		panic("command: NewDecideStockChangeHandler needs every dependency")
	}
	return DecideStockChangeHandler{uow: uow, changes: changes, batches: batches, movements: movements, policy: policy, now: now, newMovementID: newMovementID}
}

// Handle approves, rejects or withdraws the request.
func (h DecideStockChangeHandler) Handle(ctx context.Context, cmd DecideStockChangeCommand) error {
	switch cmd.Decision {
	case ApproveStockChange:
		return h.approve(ctx, cmd)
	case RejectStockChange:
		return h.decide(ctx, cmd, func(c *stockchange.Change) error { return c.Reject(cmd.ActorID, cmd.Reason, h.now()) })
	case WithdrawStockChange:
		return h.decide(ctx, cmd, func(c *stockchange.Change) error { return c.Withdraw(cmd.ActorID, h.now()) })
	}
	return fmt.Errorf("%w: decision %d", stockchange.ErrInvalid, cmd.Decision)
}

// approve applies the movement and records the decision in one transaction: a movement the batch refuses
// leaves the request pending.
func (h DecideStockChangeHandler) approve(ctx context.Context, cmd DecideStockChangeCommand) error {
	now := h.now()
	w, err := saleWindow(ctx, h.policy, cmd.TenantID, now)
	if err != nil {
		return fmt.Errorf("approve stock change: %w", err)
	}
	return h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		movementID := h.newMovementID()
		return h.changes.UpdateByID(ctx, cmd.TenantID, cmd.ID, func(c *stockchange.Change) (bool, error) {
			if err := c.Approve(cmd.ActorID, movementID.String(), now); err != nil {
				return false, err
			}
			s := c.Snapshot()
			switch s.Type {
			case stockchange.TypeRebatch:
				return true, h.rebatch(ctx, s, movementID, now, w)
			case batch.MovementReversal:
				return true, h.reverse(ctx, s, movementID, now)
			}
			if _, err := applyMovement(ctx, h.batches, h.movements, LogStockMovementCommand{
				TenantID: cmd.TenantID, BatchID: s.BatchID, ActorMembershipID: s.RequestedBy,
				Type: s.Type, Direction: s.Direction, Quantity: s.Quantity, Reason: s.Reason,
				Correctable: true,
			}, s.Quantity, movementID, now, w); err != nil {
				return false, err
			}
			return true, nil
		})
	})
}

// rebatch moves the units from the recorded batch to the right one, one ledger row on each side.
// movementID names the outgoing row. It must run inside a unit of work.
func (h DecideStockChangeHandler) rebatch(ctx context.Context, s stockchange.Snapshot, movementID stockmovement.ID, now time.Time, w batch.SaleWindow) error {
	// Lock both batches in id order first, so opposite re-batches cannot deadlock.
	var source, target *batch.Batch
	err := h.batches.UpdateByIDs(ctx, s.TenantID, []batch.ID{s.BatchID, s.TargetBatchID}, func(b *batch.Batch) (bool, error) {
		if b.ID() == s.BatchID {
			source = b
		} else {
			target = b
		}
		return false, nil
	})
	if err != nil {
		return err
	}
	if source == nil || target == nil {
		return batch.ErrNotFound
	}
	if source.ProductID() != target.ProductID() {
		return stockchange.ErrNotSameProduct
	}
	cost, costKnown := source.PurchasePricePaise()
	reference := string(s.ID)
	if _, err := applyMovement(ctx, h.batches, h.movements, LogStockMovementCommand{
		TenantID: s.TenantID, BatchID: s.BatchID, ActorMembershipID: s.RequestedBy,
		Type: batch.MovementRebatchOut, Reason: s.Reason, SourceReference: &reference, Correctable: true,
	}, s.Quantity, movementID, now, w); err != nil {
		return err
	}
	var quarantined bool
	err = h.batches.UpdateByID(ctx, s.TenantID, s.TargetBatchID, func(b *batch.Batch) (bool, error) {
		var err error
		quarantined, err = b.ReceiveRebatched(s.Quantity, cost, costKnown, now, w.Today)
		target = b
		return err == nil, err
	})
	if err != nil {
		return err
	}
	types := []batch.MovementType{batch.MovementRebatchIn}
	if quarantined {
		types = append(types, batch.MovementQuarantine)
	}
	for _, mt := range types {
		m, err := stockmovement.New(h.newMovementID(), stockmovement.Spec{
			BatchID: target.ID(), ProductID: target.ProductID(), TenantID: s.TenantID, Type: mt,
			Quantity: s.Quantity, QuantityOnHandAfter: target.QuantityOnHand(), Reason: s.Reason,
			ActorMembershipID: s.RequestedBy, SourceReference: &reference,
		}, now)
		if err != nil {
			return fmt.Errorf("rebatch: construct movement: %w", err)
		}
		if err := h.movements.Add(ctx, m); err != nil {
			return fmt.Errorf("rebatch: persist movement: %w", err)
		}
	}
	return nil
}

func (h DecideStockChangeHandler) decide(ctx context.Context, cmd DecideStockChangeCommand, apply func(*stockchange.Change) error) error {
	return h.changes.UpdateByID(ctx, cmd.TenantID, cmd.ID, func(c *stockchange.Change) (bool, error) {
		if err := apply(c); err != nil {
			return false, err
		}
		return true, nil
	})
}
