package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockcount"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
)

// MaxCountEntries bounds the quantities one call enters.
const MaxCountEntries = 500

// StockedBatchLister lists the batches a count covers.
type StockedBatchLister interface {
	// StockedBatchIDs returns at most limit batches with stock on hand.
	StockedBatchIDs(ctx context.Context, tenantID tenancy.ID, limit int) ([]batch.ID, error)
}

// StartStockCountCommand opens a count of every batch with stock on hand.
type StartStockCountCommand struct {
	TenantID tenancy.ID
	ActorID  memberid.ID
}

// StartStockCountHandler opens a count.
type StartStockCountHandler struct {
	stocked StockedBatchLister
	counts  stockcount.Repository
	now     func() time.Time
	newID   func() stockcount.ID
}

// NewStartStockCountHandler wires the handler.
func NewStartStockCountHandler(stocked StockedBatchLister, counts stockcount.Repository, now func() time.Time, newID func() stockcount.ID) StartStockCountHandler {
	if stocked == nil || counts == nil || now == nil || newID == nil {
		panic("command: NewStartStockCountHandler needs batches, counts, clock and id factory")
	}
	return StartStockCountHandler{stocked: stocked, counts: counts, now: now, newID: newID}
}

// Handle opens the count and returns its id.
func (h StartStockCountHandler) Handle(ctx context.Context, cmd StartStockCountCommand) (stockcount.ID, error) {
	batches, err := h.stocked.StockedBatchIDs(ctx, cmd.TenantID, stockcount.MaxLines+1)
	if err != nil {
		return "", fmt.Errorf("start stock count: %w", err)
	}
	c, err := stockcount.New(h.newID(), cmd.TenantID, cmd.ActorID, batches, h.now())
	if err != nil {
		return "", err
	}
	if err := h.counts.Add(ctx, c); err != nil {
		return "", fmt.Errorf("start stock count: %w", err)
	}
	return c.ID(), nil
}

// CountEntry is what was found of one batch.
type CountEntry struct {
	BatchID batch.ID
	Counted int64
}

// EnterStockCountCommand enters quantities on an open count.
type EnterStockCountCommand struct {
	TenantID tenancy.ID
	ActorID  memberid.ID
	ID       stockcount.ID
	Entries  []CountEntry
}

// EnterStockCountHandler records counted quantities beside what the books hold right then.
type EnterStockCountHandler struct {
	uow     pg.UnitOfWork
	counts  stockcount.Repository
	batches batch.Repository
}

// NewEnterStockCountHandler wires the handler.
func NewEnterStockCountHandler(uow pg.UnitOfWork, counts stockcount.Repository, batches batch.Repository) EnterStockCountHandler {
	if uow == nil || counts == nil || batches == nil {
		panic("command: NewEnterStockCountHandler needs every dependency")
	}
	return EnterStockCountHandler{uow: uow, counts: counts, batches: batches}
}

// Handle enters all the quantities, or none.
func (h EnterStockCountHandler) Handle(ctx context.Context, cmd EnterStockCountCommand) error {
	if len(cmd.Entries) == 0 || len(cmd.Entries) > MaxCountEntries {
		return fmt.Errorf("%w: send 1 to %d lines", stockcount.ErrInvalid, MaxCountEntries)
	}
	return h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		return h.counts.UpdateByID(ctx, cmd.TenantID, cmd.ID, func(c *stockcount.Count) (bool, error) {
			onHand, err := h.onHand(ctx, cmd)
			if err != nil {
				return false, fmt.Errorf("enter stock count: %w", err)
			}
			for _, e := range cmd.Entries {
				qty, ok := onHand[e.BatchID]
				if !ok {
					return false, fmt.Errorf("enter stock count: batch %s: %w", e.BatchID, batch.ErrNotFound)
				}
				if err := c.Record(cmd.ActorID, e.BatchID, qty, e.Counted); err != nil {
					return false, err
				}
			}
			return true, nil
		})
	})
}

// onHand locks the entered batches in id order and reads what the books hold.
func (h EnterStockCountHandler) onHand(ctx context.Context, cmd EnterStockCountCommand) (map[batch.ID]int64, error) {
	ids := make([]batch.ID, len(cmd.Entries))
	for i, e := range cmd.Entries {
		ids[i] = e.BatchID
	}
	out := make(map[batch.ID]int64, len(ids))
	err := h.batches.UpdateByIDs(ctx, cmd.TenantID, ids, func(b *batch.Batch) (bool, error) {
		out[b.ID()] = b.QuantityOnHand()
		return false, nil
	})
	return out, err
}

// StockCountDecision is what a member does with a count.
type StockCountDecision int

// The four decisions.
const (
	SubmitStockCount StockCountDecision = iota + 1
	ReturnStockCount
	PostStockCount
	CancelStockCount
)

// DecideStockCountCommand names a count, who acts on it and how. Reason is for a return.
type DecideStockCountCommand struct {
	TenantID tenancy.ID
	ActorID  memberid.ID
	ID       stockcount.ID
	Decision StockCountDecision
	Reason   string
}

// DecideStockCountHandler submits, returns, posts or cancels a count.
type DecideStockCountHandler struct {
	uow           pg.UnitOfWork
	counts        stockcount.Repository
	batches       batch.Repository
	movements     stockmovement.Repository
	policy        PolicyReader
	now           func() time.Time
	newMovementID func() stockmovement.ID
}

// NewDecideStockCountHandler wires the handler.
func NewDecideStockCountHandler(uow pg.UnitOfWork, counts stockcount.Repository, batches batch.Repository, movements stockmovement.Repository, policy PolicyReader, now func() time.Time, newMovementID func() stockmovement.ID) DecideStockCountHandler {
	if uow == nil || counts == nil || batches == nil || movements == nil || policy == nil || now == nil || newMovementID == nil {
		panic("command: NewDecideStockCountHandler needs every dependency")
	}
	return DecideStockCountHandler{uow: uow, counts: counts, batches: batches, movements: movements, policy: policy, now: now, newMovementID: newMovementID}
}

// Handle applies the decision to the count.
func (h DecideStockCountHandler) Handle(ctx context.Context, cmd DecideStockCountCommand) error {
	now := h.now()
	switch cmd.Decision {
	case SubmitStockCount:
		return h.decide(ctx, cmd, func(c *stockcount.Count) error { return c.Submit(cmd.ActorID, now) })
	case ReturnStockCount:
		return h.decide(ctx, cmd, func(c *stockcount.Count) error { return c.Return(cmd.ActorID, cmd.Reason) })
	case CancelStockCount:
		return h.decide(ctx, cmd, func(c *stockcount.Count) error { return c.Cancel(cmd.ActorID, now) })
	case PostStockCount:
		return h.post(ctx, cmd, now)
	}
	return fmt.Errorf("%w: decision %d", stockcount.ErrInvalid, cmd.Decision)
}

// post adjusts every differing batch and closes the count in one transaction: a movement one batch
// refuses leaves the count submitted and no stock moved.
func (h DecideStockCountHandler) post(ctx context.Context, cmd DecideStockCountCommand, now time.Time) error {
	w, err := saleWindow(ctx, h.policy, cmd.TenantID, now)
	if err != nil {
		return fmt.Errorf("post stock count: %w", err)
	}
	return h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		return h.counts.UpdateByID(ctx, cmd.TenantID, cmd.ID, func(c *stockcount.Count) (bool, error) {
			if err := c.Post(cmd.ActorID, now); err != nil {
				return false, err
			}
			submitter, ref := c.Snapshot().SubmittedBy, countReference(cmd.ID)
			for _, l := range c.Differences() {
				direction, magnitude := batch.DirectionUp, l.Difference()
				if magnitude < 0 {
					direction, magnitude = batch.DirectionDown, -magnitude
				}
				if _, err := applyMovement(ctx, h.batches, h.movements, LogStockMovementCommand{
					TenantID: cmd.TenantID, BatchID: l.BatchID, ActorMembershipID: submitter,
					Type: batch.MovementAdjustment, Direction: direction, Quantity: magnitude, Reason: "stock count", SourceReference: &ref,
					Correctable: true,
				}, magnitude, h.newMovementID(), now, w); err != nil {
					return false, h.lineError(ctx, cmd.TenantID, l.BatchID, err)
				}
			}
			return true, nil
		})
	})
}

// countReference is the source reference of the movements a posted count wrote.
func countReference(id stockcount.ID) string { return "stock_count:" + id.String() }

// lineError names the line that stopped a posting by its batch number.
func (h DecideStockCountHandler) lineError(ctx context.Context, tenantID tenancy.ID, id batch.ID, cause error) error {
	name := id.String()
	if b, err := h.batches.GetByID(ctx, tenantID, id); err == nil && b.HasBatchNumber() {
		name = b.BatchNumber()
	}
	return fmt.Errorf("batch %s: %w", name, cause)
}

func (h DecideStockCountHandler) decide(ctx context.Context, cmd DecideStockCountCommand, apply func(*stockcount.Count) error) error {
	return h.counts.UpdateByID(ctx, cmd.TenantID, cmd.ID, func(c *stockcount.Count) (bool, error) {
		if err := apply(c); err != nil {
			return false, err
		}
		return true, nil
	})
}
