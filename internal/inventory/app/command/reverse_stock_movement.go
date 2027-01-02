package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockchange"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockcount"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
)

// ReverseStockMovementCommand asks to take back one movement made in error.
type ReverseStockMovementCommand struct {
	TenantID   tenancy.ID
	ActorID    memberid.ID
	MovementID stockmovement.ID
	Reason     string
}

// ReverseStockMovementResult has one of the two set: the request waiting for approval, or the ledger row
// of a reversal that needed none.
type ReverseStockMovementResult struct {
	RequestID  stockchange.ID
	MovementID stockmovement.ID
}

// ReverseStockMovementHandler reverses through the same approval as the original: a quarantine or release
// is undone at once, everything else becomes a stock-change request.
type ReverseStockMovementHandler struct {
	uow           pg.UnitOfWork
	batches       batch.Repository
	movements     stockmovement.Repository
	changes       stockchange.Repository
	policy        PolicyReader
	now           func() time.Time
	newMovementID func() stockmovement.ID
	newChangeID   func() stockchange.ID
}

// NewReverseStockMovementHandler wires the handler.
func NewReverseStockMovementHandler(uow pg.UnitOfWork, batches batch.Repository, movements stockmovement.Repository, changes stockchange.Repository, policy PolicyReader, now func() time.Time, newMovementID func() stockmovement.ID, newChangeID func() stockchange.ID) ReverseStockMovementHandler {
	if uow == nil || batches == nil || movements == nil || changes == nil || policy == nil || now == nil || newMovementID == nil || newChangeID == nil {
		panic("command: NewReverseStockMovementHandler needs every dependency")
	}
	return ReverseStockMovementHandler{uow: uow, batches: batches, movements: movements, changes: changes, policy: policy, now: now, newMovementID: newMovementID, newChangeID: newChangeID}
}

// Handle undoes the movement or records the request to, refusing [stockmovement.ErrNotReversible] and
// [stockmovement.ErrAlreadyReversed].
func (h ReverseStockMovementHandler) Handle(ctx context.Context, cmd ReverseStockMovementCommand) (ReverseStockMovementResult, error) {
	original, err := h.movements.GetByID(ctx, cmd.TenantID, cmd.MovementID)
	if err != nil {
		return ReverseStockMovementResult{}, fmt.Errorf("reverse stock movement: %w", err)
	}
	if err := original.CheckReversible(); err != nil {
		return ReverseStockMovementResult{}, err
	}
	reversed, err := h.movements.ListReversed(ctx, cmd.TenantID, []stockmovement.ID{cmd.MovementID})
	if err != nil {
		return ReverseStockMovementResult{}, fmt.Errorf("reverse stock movement: %w", err)
	}
	if reversed[cmd.MovementID] {
		return ReverseStockMovementResult{}, stockmovement.ErrAlreadyReversed
	}
	switch original.Type() {
	case batch.MovementQuarantine:
		return h.undo(ctx, cmd, original, batch.MovementReleaseQuarantine)
	case batch.MovementReleaseQuarantine:
		return h.undo(ctx, cmd, original, batch.MovementQuarantine)
	}
	c, err := reversalRequest(h.newChangeID(), cmd.ActorID, original, cmd.Reason, h.now())
	if err != nil {
		return ReverseStockMovementResult{}, err
	}
	if err := h.changes.Add(ctx, c); err != nil {
		return ReverseStockMovementResult{}, fmt.Errorf("reverse stock movement: %w", err)
	}
	return ReverseStockMovementResult{RequestID: c.ID()}, nil
}

// undo applies the opposite quarantine movement under the batch's normal rules.
func (h ReverseStockMovementHandler) undo(ctx context.Context, cmd ReverseStockMovementCommand, original *stockmovement.Movement, opposite batch.MovementType) (ReverseStockMovementResult, error) {
	now := h.now()
	w, err := saleWindow(ctx, h.policy, cmd.TenantID, now)
	if err != nil {
		return ReverseStockMovementResult{}, fmt.Errorf("reverse stock movement: %w", err)
	}
	id := h.newMovementID()
	err = h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		_, err := applyMovement(ctx, h.batches, h.movements, LogStockMovementCommand{
			TenantID: cmd.TenantID, BatchID: original.BatchID(), ActorMembershipID: cmd.ActorID,
			Type: opposite, Reason: cmd.Reason, ReversesMovementID: original.ID(),
		}, magnitudeOf(original), id, now, w)
		return err
	})
	if err != nil {
		return ReverseStockMovementResult{}, err
	}
	return ReverseStockMovementResult{MovementID: id}, nil
}

func magnitudeOf(m *stockmovement.Movement) int64 { return max(m.Quantity(), -m.Quantity()) }

func reversalRequest(id stockchange.ID, actor memberid.ID, original *stockmovement.Movement, reason string, now time.Time) (*stockchange.Change, error) {
	return stockchange.New(stockchange.Snapshot{
		ID: id, TenantID: original.TenantID(), BatchID: original.BatchID(), Type: batch.MovementReversal,
		Quantity: magnitudeOf(original), Reason: reason, RequestedBy: actor, ReversesMovementID: original.ID().String(),
	}, now)
}

// ReverseStockCountCommand asks to take back what a posted count adjusted.
type ReverseStockCountCommand struct {
	TenantID tenancy.ID
	ActorID  memberid.ID
	ID       stockcount.ID
	Reason   string
}

// ReverseStockCountResult names the requests waiting for approval.
type ReverseStockCountResult struct {
	RequestIDs []stockchange.ID
}

// ReverseStockCountHandler requests one reversal for each movement the count posted; each waits in the
// approval queue like any other.
type ReverseStockCountHandler struct {
	uow       pg.UnitOfWork
	counts    stockcount.Repository
	movements stockmovement.Repository
	changes   stockchange.Repository
	now       func() time.Time
	newID     func() stockchange.ID
}

// NewReverseStockCountHandler wires the handler.
func NewReverseStockCountHandler(uow pg.UnitOfWork, counts stockcount.Repository, movements stockmovement.Repository, changes stockchange.Repository, now func() time.Time, newID func() stockchange.ID) ReverseStockCountHandler {
	if uow == nil || counts == nil || movements == nil || changes == nil || now == nil || newID == nil {
		panic("command: NewReverseStockCountHandler needs every dependency")
	}
	return ReverseStockCountHandler{uow: uow, counts: counts, movements: movements, changes: changes, now: now, newID: newID}
}

// Handle records the requests. Movements already reversed or waiting are left out;
// it refuses when none is left.
func (h ReverseStockCountHandler) Handle(ctx context.Context, cmd ReverseStockCountCommand) (ReverseStockCountResult, error) {
	var requested []stockchange.ID
	err := h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		// Holding the count's row makes two reversals of one count take turns.
		if err := h.counts.UpdateByID(ctx, cmd.TenantID, cmd.ID, func(*stockcount.Count) (bool, error) { return false, nil }); err != nil {
			return err
		}
		posted, err := h.movements.ListByReference(ctx, cmd.TenantID, countReference(cmd.ID))
		if err != nil {
			return err
		}
		ids := make([]stockmovement.ID, len(posted))
		for i, m := range posted {
			ids[i] = m.ID()
		}
		reversed, err := h.movements.ListReversed(ctx, cmd.TenantID, ids)
		if err != nil {
			return err
		}
		refusal := stockmovement.ErrNotReversible
		for _, m := range posted {
			if m.CheckReversible() != nil {
				continue
			}
			refusal = stockmovement.ErrAlreadyReversed
			if reversed[m.ID()] {
				continue
			}
			c, err := reversalRequest(h.newID(), cmd.ActorID, m, cmd.Reason, h.now())
			if err != nil {
				return err
			}
			switch err := h.changes.Add(ctx, c); {
			case errors.Is(err, stockmovement.ErrAlreadyReversed):
				continue
			case err != nil:
				return err
			}
			requested = append(requested, c.ID())
		}
		if len(requested) == 0 {
			return refusal
		}
		return nil
	})
	if err != nil {
		return ReverseStockCountResult{}, fmt.Errorf("reverse stock count: %w", err)
	}
	return ReverseStockCountResult{RequestIDs: requested}, nil
}

// reverse writes the ledger rows that take an approved reversal's original back. movementID names the row
// that reverses it. It must run inside a unit of work.
func (h DecideStockChangeHandler) reverse(ctx context.Context, s stockchange.Snapshot, movementID stockmovement.ID, now time.Time) error {
	original, err := h.movements.GetByID(ctx, s.TenantID, stockmovement.ID(s.ReversesMovementID))
	if err != nil {
		return err
	}
	if original.Type() == batch.MovementRebatchOut {
		return h.reverseRebatch(ctx, s, original, movementID, now)
	}
	var onHand int64
	var changed *batch.Batch
	err = h.batches.UpdateByID(ctx, s.TenantID, s.BatchID, func(b *batch.Batch) (bool, error) {
		if err := b.ReverseMovement(original.Type(), original.Quantity(), now); err != nil {
			return false, err
		}
		changed, onHand = b, b.QuantityOnHand()
		return true, nil
	})
	if err != nil {
		return err
	}
	return h.addReversal(ctx, s, movementID, original, changed, batch.MovementReversal, onHand, now)
}

// reverseRebatch takes both sides of a re-batch back: the units leave the target, with the quarantine they
// arrived into, and return to the source.
func (h DecideStockChangeHandler) reverseRebatch(ctx context.Context, s stockchange.Snapshot, out *stockmovement.Movement, movementID stockmovement.ID, now time.Time) error {
	rows, err := h.movements.ListByReference(ctx, s.TenantID, *out.SourceReference())
	if err != nil {
		return err
	}
	var in, held *stockmovement.Movement
	for _, m := range rows {
		switch m.Type() {
		case batch.MovementRebatchIn:
			in = m
		case batch.MovementQuarantine:
			held = m
		}
	}
	if in == nil {
		return fmt.Errorf("%w: the incoming side of the re-batch", stockmovement.ErrNotFound)
	}
	var source, target *batch.Batch
	if err := h.batches.UpdateByIDs(ctx, s.TenantID, []batch.ID{out.BatchID(), in.BatchID()}, func(b *batch.Batch) (bool, error) {
		if b.ID() == out.BatchID() {
			source = b
		} else {
			target = b
		}
		return false, nil
	}); err != nil {
		return err
	}
	if source == nil || target == nil {
		return batch.ErrNotFound
	}
	// The units came in at the source's cost, which taking them out of it did not change.
	cost, costKnown := source.PurchasePricePaise()
	var heldOnHand, targetOnHand, sourceOnHand int64
	if err := h.batches.UpdateByID(ctx, s.TenantID, target.ID(), func(b *batch.Batch) (bool, error) {
		if held != nil {
			if err := b.ReverseMovement(held.Type(), held.Quantity(), now); err != nil {
				return false, err
			}
			heldOnHand = b.QuantityOnHand()
		}
		if err := b.ReturnRebatched(in.Quantity(), cost, costKnown, now); err != nil {
			return false, err
		}
		target, targetOnHand = b, b.QuantityOnHand()
		return true, nil
	}); err != nil {
		return err
	}
	if err := h.batches.UpdateByID(ctx, s.TenantID, source.ID(), func(b *batch.Batch) (bool, error) {
		if err := b.ReverseMovement(out.Type(), out.Quantity(), now); err != nil {
			return false, err
		}
		source, sourceOnHand = b, b.QuantityOnHand()
		return true, nil
	}); err != nil {
		return err
	}
	if held != nil {
		if err := h.addReversal(ctx, s, h.newMovementID(), held, target, batch.MovementReleaseQuarantine, heldOnHand, now); err != nil {
			return err
		}
	}
	if err := h.addReversal(ctx, s, h.newMovementID(), in, target, batch.MovementReversal, targetOnHand, now); err != nil {
		return err
	}
	return h.addReversal(ctx, s, movementID, out, source, batch.MovementReversal, sourceOnHand, now)
}

// addReversal writes the row that points at original: its quantity negated, or a release's own positive one.
func (h DecideStockChangeHandler) addReversal(ctx context.Context, s stockchange.Snapshot, id stockmovement.ID, original *stockmovement.Movement, b *batch.Batch, mt batch.MovementType, onHandAfter int64, now time.Time) error {
	quantity := -original.Quantity()
	if mt == batch.MovementReleaseQuarantine {
		quantity = original.Quantity()
	}
	m, err := stockmovement.New(id, stockmovement.Spec{
		BatchID: b.ID(), ProductID: b.ProductID(), TenantID: s.TenantID, Type: mt, Quantity: quantity,
		QuantityOnHandAfter: onHandAfter, Reason: s.Reason, ActorMembershipID: s.RequestedBy,
		ReversesMovementID: original.ID(),
	}, now)
	if err != nil {
		return fmt.Errorf("reverse: construct movement: %w", err)
	}
	if err := h.movements.Add(ctx, m); err != nil {
		return fmt.Errorf("reverse: persist movement: %w", err)
	}
	return nil
}
