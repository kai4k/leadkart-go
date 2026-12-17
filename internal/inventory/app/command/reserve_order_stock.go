package command

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/batch"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/product"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockmovement"
	"github.com/leadkart/leadkart-go/internal/inventory/domain/stockrequest"
	"github.com/leadkart/leadkart-go/internal/inventory/integrationevents"
)

// ReserveLine is one product + quantity to reserve for a confirmed order.
type ReserveLine struct {
	ProductID product.ID
	Quantity  int64
	// UnitSalePaise is the highest rate the order sells this product at (0 = not given). DPCO: a
	// pack is never sold above its printed MRP, so only batches whose MRP is at least this rate
	// may be allocated; FEFO order is kept among them.
	UnitSalePaise int64
}

// mayAllocate is the DPCO rule at the point stock is allocated: the batch's printed MRP covers the
// line's sale rate. A batch without an MRP (an imported batch, its mrp missing) covers no rate.
func (l ReserveLine) mayAllocate(b *batch.Batch) bool {
	if l.UnitSalePaise <= 0 {
		return true
	}
	mrp, ok := b.MRPPaise()
	return ok && mrp >= l.UnitSalePaise
}

// ErrSaleAboveMrp is an allocation of a batch whose printed MRP is below the line's sale rate
// (DPCO): refused; the redelivery plans again without that batch.
var ErrSaleAboveMrp = errors.New("inventory: sale rate above the batch's printed MRP")

// ReserveOrderStockCommand soft-commits FEFO stock to a confirmed order under
// the true-hold model (ADR 0063 §4). OrderID is the opaque cross-module order
// id used as the ledger source_reference.
type ReserveOrderStockCommand struct {
	TenantID tenant.ID
	OrderID  string
	// RequestID is the confirm's reservation request (orders.order_confirmed.v1 reservation_request_id): the reserve is
	// decided once per request in the request ledger. Required.
	RequestID         uuid.UUID
	ActorMembershipID membership.ID
	Lines             []ReserveLine
}

// ReserveOrderStockResult reports the outcome. Reserved is true only when ALL
// lines were fully reserved; AlreadyReserved signals an idempotent no-op (the
// request was decided by a prior delivery); Voided is a request the order's return
// to quotation decided first (refused order_reopened): nothing is reserved for it; Shortfalls is non-empty when stock
// was insufficient (nothing reserved — a StockReservationFailedV1 was emitted).
// When a short line has units in a batch without its number, an expiry or an MRP (an imported
// batch, which FEFO never offers), Gap names that batch: the gap to fill for the
// order to be served. The shortfall is handled either way (never an error, so a
// redelivery cannot emit it twice); GapUnknown is a failed gap lookup, for the log.
type ReserveOrderStockResult struct {
	Reserved        bool
	AlreadyReserved bool
	Voided          bool
	Shortfalls      []integrationevents.ReservationShortfall
	Gap             *completeness.MissingError
	GapUnknown      error
}

// ReserveOrderStockHandler reserves stock for a confirmed order. Multi-batch,
// multi-line, single-tx: all reservations commit together or not at all, so a
// partially-stocked order never half-reserves.
//
// arch-test:idempotency-via-dedup-ledger — the reserve is decided once per request id in inventory.stock_requests: a done
// order_reservation row is written in the reserve's own transaction, before any batch moves, so a redelivery (or a
// reserve the order's return to quotation voided first) finds the request decided and moves nothing.
type ReserveOrderStockHandler struct {
	uow           pg.UnitOfWork
	batches       batch.Repository
	movements     stockmovement.Repository
	ledger        ReservationLedger
	requests      stockrequest.Repository
	enqueuer      OutboxEnqueuer
	policy        PolicyReader
	now           func() time.Time
	newMovementID func() stockmovement.ID
}

// NewReserveOrderStockHandler wires the handler. newMovementID is required
// (TestArch_HandlersInjectIDFactory); requests is the request ledger the reserve is decided in.
func NewReserveOrderStockHandler(uow pg.UnitOfWork, batches batch.Repository, movements stockmovement.Repository, ledger ReservationLedger, requests stockrequest.Repository, enqueuer OutboxEnqueuer, policy PolicyReader, now func() time.Time, newMovementID func() stockmovement.ID) ReserveOrderStockHandler {
	if newMovementID == nil {
		panic("command: NewReserveOrderStockHandler newMovementID required")
	}
	if now == nil || requests == nil {
		panic("command: NewReserveOrderStockHandler now and the request ledger required")
	}
	return ReserveOrderStockHandler{
		uow: uow, batches: batches, movements: movements, ledger: ledger, requests: requests,
		enqueuer: enqueuer, policy: policy, now: now, newMovementID: newMovementID,
	}
}

// emptyAnswer is the answer of an order reservation in the request ledger: a reservation sends no reply (a shortfall
// is its only event, and writes no row), so its decision carries none.
var emptyAnswer = []byte(`{}`)

// errAlreadyDecided rolls back a reserve whose request another transaction decided first (a concurrent redelivery, or
// the order's return to quotation voiding it).
var errAlreadyDecided = errors.New("inventory: the reservation request was decided meanwhile")

// allocation is one planned reservation: take Quantity from BatchID (of Product), for a line sold
// at unitSalePaise.
type allocation struct {
	productID     product.ID
	batchID       batch.ID
	quantity      int64
	unitSalePaise int64
}

// Handle reserves stock for the order. See [ReserveOrderStockResult].
func (h ReserveOrderStockHandler) Handle(ctx context.Context, cmd ReserveOrderStockCommand) (ReserveOrderStockResult, error) {
	if cmd.TenantID.IsZero() {
		return ReserveOrderStockResult{}, fmt.Errorf("%w: tenant id required", batch.ErrInvalid)
	}
	if cmd.OrderID == "" {
		return ReserveOrderStockResult{}, fmt.Errorf("%w: order id required", batch.ErrInvalid)
	}
	if len(cmd.Lines) == 0 {
		return ReserveOrderStockResult{}, fmt.Errorf("%w: at least one line required", batch.ErrInvalid)
	}
	if cmd.RequestID == uuid.Nil {
		// Every nil id would share one ledger row: a second order's reserve would find the first's decision.
		return ReserveOrderStockResult{}, fmt.Errorf("%w: reservation request id required", batch.ErrInvalid)
	}

	// Idempotency: a request already decided (reserved by a prior delivery, or voided by the order's return to
	// quotation) moves nothing. The ledger row is written again in the reserve's transaction, so a decision made
	// between this probe and that transaction rolls the reserve back.
	if decided, res, err := h.decided(ctx, cmd); decided || err != nil {
		return res, err
	}

	now := h.now()
	// The ONE expiry bound: FEFO never offers a batch past the company cut-off.
	w, err := saleWindow(ctx, h.policy, cmd.TenantID, now)
	if err != nil {
		return ReserveOrderStockResult{}, fmt.Errorf("reserve order stock: %w", err)
	}
	plan, shortfalls, err := h.plan(ctx, cmd, w)
	if err != nil {
		return ReserveOrderStockResult{}, err
	}
	if len(shortfalls) > 0 {
		if eerr := h.emitShortfall(ctx, cmd, shortfalls, now); eerr != nil {
			return ReserveOrderStockResult{}, eerr
		}
		// The shortfall is committed; a batch waiting for its expiry or MRP is named in the result.
		gap, gerr := h.gapOf(ctx, cmd.TenantID, shortfalls, w.MinSellable)
		return ReserveOrderStockResult{Shortfalls: shortfalls, Gap: gap, GapUnknown: gerr}, nil
	}

	if err := h.apply(ctx, cmd, plan, now, w.Today); err != nil {
		if errors.Is(err, errAlreadyDecided) {
			_, res, derr := h.decided(ctx, cmd)
			return res, derr
		}
		return ReserveOrderStockResult{}, err
	}
	return ReserveOrderStockResult{Reserved: true}, nil
}

// decided reports whether the request is in the ledger already, with the result that answers it: reserved by a prior
// delivery, or voided by the order's return to quotation.
func (h ReserveOrderStockHandler) decided(ctx context.Context, cmd ReserveOrderStockCommand) (bool, ReserveOrderStockResult, error) {
	prior, err := h.requests.GetByID(ctx, cmd.TenantID, stockrequest.ID(cmd.RequestID.String()))
	switch {
	case errors.Is(err, stockrequest.ErrNotFound):
		return false, ReserveOrderStockResult{}, nil
	case err != nil:
		return false, ReserveOrderStockResult{}, fmt.Errorf("reserve order stock: read the request ledger: %w", err)
	case prior.Outcome() == stockrequest.OutcomeRefused:
		return true, ReserveOrderStockResult{Voided: true}, nil
	}
	return true, ReserveOrderStockResult{AlreadyReserved: true}, nil
}

// plan computes the FEFO allocation for every line. Reads (no lock) outside the
// reservation tx; the in-tx ApplyMovement guard re-validates against locked
// state, so a TOCTOU race rolls back and redelivery re-plans. Returns either a
// full plan (shortfalls empty) or the shortfalls (plan ignored). A batch whose
// printed MRP is below the line's sale rate is never allocated (DPCO): its units
// do not count as available, so a line only such stock could fill is a shortfall.
func (h ReserveOrderStockHandler) plan(ctx context.Context, cmd ReserveOrderStockCommand, w batch.SaleWindow) ([]allocation, []integrationevents.ReservationShortfall, error) {
	var plan []allocation
	var shortfalls []integrationevents.ReservationShortfall
	for _, line := range cmd.Lines {
		if line.Quantity <= 0 {
			return nil, nil, fmt.Errorf("%w: line quantity must be > 0 (product %s)", batch.ErrInvalid, line.ProductID)
		}
		fefo, err := h.batches.ListFefoForProduct(ctx, cmd.TenantID, line.ProductID, w.MinSellable)
		if err != nil {
			return nil, nil, fmt.Errorf("reserve order stock: fefo %s: %w", line.ProductID, err)
		}
		remaining := line.Quantity
		var available int64
		for _, b := range fefo {
			if !line.mayAllocate(b) {
				continue
			}
			avail := b.AvailableQuantity()
			available += avail
			if remaining == 0 || avail <= 0 {
				continue
			}
			take := min(remaining, avail)
			plan = append(plan, allocation{productID: line.ProductID, batchID: b.ID(), quantity: take, unitSalePaise: line.UnitSalePaise})
			remaining -= take
		}
		if remaining > 0 {
			pid, perr := uuid.Parse(line.ProductID.String())
			if perr != nil {
				return nil, nil, fmt.Errorf("reserve order stock: parse product id %s: %w", line.ProductID, perr)
			}
			shortfalls = append(shortfalls, integrationevents.ReservationShortfall{
				ProductID:         pid,
				RequestedQuantity: line.Quantity,
				AvailableQuantity: available,
			})
		}
	}
	if len(shortfalls) > 0 {
		return nil, shortfalls, nil
	}
	return plan, nil, nil
}

// apply reserves every planned allocation in ONE tenant tx — all-or-nothing.
func (h ReserveOrderStockHandler) apply(ctx context.Context, cmd ReserveOrderStockCommand, plan []allocation, now, today time.Time) error {
	ref := cmd.OrderID
	reason := truncateReason("order reservation: " + cmd.OrderID)
	err := h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		// The request is decided first, before any batch moves: its key is the request id, so a reserve decided
		// meanwhile (a concurrent redelivery, or the reopen's void, which inserts the same key) conflicts here and the
		// whole reserve rolls back.
		row, err := stockrequest.NewDone(stockrequest.ID(cmd.RequestID.String()), cmd.TenantID, stockrequest.KindOrderReservation, cmd.OrderID,
			emptyAnswer, cmd.ActorMembershipID, now)
		if err != nil {
			return fmt.Errorf("reserve order stock: %w", err)
		}
		if err := h.requests.Add(ctx, row); err != nil {
			if errors.Is(err, stockrequest.ErrAlreadyDecided) {
				return errAlreadyDecided
			}
			return fmt.Errorf("reserve order stock: record the decision: %w", err)
		}
		// The window is resolved AGAIN inside the transaction: the plan was made before it,
		// and the business day or the company rule may have moved since (review S6). A batch
		// that is no longer sellable is refused (the retry plans again and sees the shortfall).
		w, werr := saleWindow(ctx, h.policy, cmd.TenantID, h.now())
		if werr != nil {
			return fmt.Errorf("reserve order stock: %w", werr)
		}
		today = w.Today
		// Batch locks are taken in batch-id order, the order the release and the shipment use
		// (lockedOrderHold), so a reserve and a dispatch sharing two batches queue instead of
		// deadlocking. The plan is by line, then FEFO; a copy is sorted, the plan is not changed.
		ordered := slices.Clone(plan)
		slices.SortStableFunc(ordered, func(x, y allocation) int { return cmp.Compare(x.batchID, y.batchID) })
		for _, a := range ordered {
			var loaded *batch.Batch
			updErr := h.batches.UpdateByID(ctx, cmd.TenantID, a.batchID, func(b *batch.Batch) (bool, error) {
				if gap := missingToSell(b); gap != nil {
					return false, gap
				}
				if !w.IsSellable(b.ExpiryDate()) {
					return false, fmt.Errorf("%w: batch %s is no longer sellable", batch.ErrExpired, a.batchID)
				}
				// DPCO, re-checked on the locked row: the printed MRP covers the sale rate.
				if !(ReserveLine{UnitSalePaise: a.unitSalePaise}).mayAllocate(b) {
					mrp, _ := b.MRPPaise()
					return false, fmt.Errorf("%w: batch %s is printed at %d paise, below the sale rate %d", ErrSaleAboveMrp, a.batchID, mrp, a.unitSalePaise)
				}
				if merr := b.ApplyMovement(batch.MovementReservation, a.quantity, now, today); merr != nil {
					return false, namedSaleGap(b, merr)
				}
				loaded = b
				return true, nil
			})
			if updErr != nil {
				return fmt.Errorf("reserve order stock: reserve batch %s: %w", a.batchID, updErr)
			}
			m, merr := stockmovement.New(h.newMovementID(), stockmovement.Spec{
				BatchID:             a.batchID,
				ProductID:           a.productID,
				TenantID:            cmd.TenantID,
				Type:                batch.MovementReservation,
				Quantity:            a.quantity,
				QuantityOnHandAfter: loaded.QuantityOnHand(),
				Reason:              reason,
				ActorMembershipID:   cmd.ActorMembershipID,
				SourceReference:     &ref,
			}, now)
			if merr != nil {
				return fmt.Errorf("reserve order stock: construct movement: %w", merr)
			}
			if aerr := h.movements.Add(ctx, m); aerr != nil {
				return fmt.Errorf("reserve order stock: persist movement: %w", aerr)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return nil
}

// gapOf names a batch that holds free units of the first short product that has one but lacks its
// number, an expiry or an MRP: FEFO never offers such a batch (the invoice would refuse it), so it is the gap
// that stopped the order. nil when no short product has one (the stock is simply not there).
func (h ReserveOrderStockHandler) gapOf(ctx context.Context, tenantID tenant.ID, shortfalls []integrationevents.ReservationShortfall, minSellable time.Time) (*completeness.MissingError, error) {
	for _, s := range shortfalls {
		waiting, err := h.batches.ListIncompleteForProduct(ctx, tenantID, product.ID(s.ProductID.String()), minSellable)
		if err != nil {
			return nil, fmt.Errorf("reserve order stock: incomplete batches %s: %w", s.ProductID, err)
		}
		if len(waiting) > 0 {
			return missingOnBatch(waiting[0]), nil
		}
	}
	return nil, nil //nolint:nilnil // nil gap is "the stock is simply not there", by contract
}

// emitShortfall publishes StockReservationFailedV1 to the outbox (nothing was
// reserved). A tiny UoW tx carries the outbox write.
func (h ReserveOrderStockHandler) emitShortfall(ctx context.Context, cmd ReserveOrderStockCommand, shortfalls []integrationevents.ReservationShortfall, now time.Time) error {
	orderID, err := uuid.Parse(cmd.OrderID)
	if err != nil {
		return fmt.Errorf("reserve order stock: parse order id %q: %w", cmd.OrderID, err)
	}
	tenantID, err := uuid.Parse(cmd.TenantID.String())
	if err != nil {
		return fmt.Errorf("reserve order stock: parse tenant id: %w", err)
	}
	evt := integrationevents.StockReservationFailedV1{
		OrderID:       orderID,
		TenantIDClaim: tenantID,
		Shortfalls:    shortfalls,
		FailedAtUTC:   now.UTC(),
	}
	return h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		return h.enqueuer.EnqueueInTx(ctx, evt)
	})
}

// truncateReason caps a reason at stockmovement.ReasonMaxLength.
func truncateReason(s string) string {
	if len(s) > stockmovement.ReasonMaxLength {
		return s[:stockmovement.ReasonMaxLength]
	}
	return s
}
