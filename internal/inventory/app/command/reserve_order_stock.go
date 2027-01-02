package command

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/leadkart/leadkart-go/internal/common/textlimit"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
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
	TenantID tenancy.ID
	OrderID  string
	// RequestID is the confirm's reservation request (orders.order_confirmed.v1 reservation_request_id): the reserve is
	// decided once per request in the request ledger. Required.
	RequestID         uuid.UUID
	ActorMembershipID memberid.ID
	Lines             []ReserveLine
}

// ReserveOrderStockResult reports the outcome. Reserved is true only when ALL
// lines were fully reserved; AlreadyReserved signals an idempotent no-op (the
// request was held by a prior delivery); Voided is a request the order's return
// to quotation decided first (refused order_reopened): nothing is reserved for it; Shortfalls is non-empty when stock
// was insufficient (nothing reserved unless the company keeps the available units), now or when a prior delivery decided it.
// When a short line has units in a batch without its number, an expiry or an MRP (an imported
// batch, which FEFO never offers), Gap names that batch: the gap to fill for the
// order to be served. The shortfall is decided either way (never an error for the gap);
// GapUnknown is a failed gap lookup, for the log.
type ReserveOrderStockResult struct {
	Reserved        bool
	AlreadyReserved bool
	Voided          bool
	Shortfalls      []integrationevents.ReservationShortfall
	Gap             *completeness.MissingError
	GapUnknown      error
}

// ReserveOrderStockHandler reserves stock for a confirmed order. Multi-batch,
// multi-line, single-tx: all reservations commit together or not at all. A
// partially-stocked order reserves nothing unless the company keeps the available units.
//
// Idempotent by dedup-ledger: the reserve is decided once per request id in inventory.stock_requests: the
// order_reservation row (done, or refused stock_short) carries the answer and commits in one transaction with the
// batch moves and the outbox event, so a redelivery moves nothing and gets the same answer again. A reserve the order's
// return to quotation voided first finds the request decided and answers nothing.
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

// emptyAnswer is the answer of an order reservation that sends none: the reopen's void of a request not yet run.
var emptyAnswer = []byte(`{}`)

// errAlreadyDecided rolls back a reserve whose request another transaction decided first (a concurrent redelivery, or
// the order's return to quotation voiding it).
var errAlreadyDecided = errors.New("inventory: the reservation request was decided meanwhile")

// allocation is one planned reservation: take Quantity from BatchID (of Product), for a line sold
// at unitSalePaise.
type allocation struct {
	// held is the batch as the reserve's transaction left it: the facts of the answer.
	held          *batch.Batch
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

	// Idempotency: a request already decided moves nothing. The ledger row is written in the deciding transaction, so a
	// decision made between this probe and that transaction rolls it back.
	if decided, res, err := h.decided(ctx, cmd); decided || err != nil {
		return res, err
	}

	now := h.now()
	// The ONE expiry bound: FEFO never offers a batch past the company cut-off.
	w, err := saleWindow(ctx, h.policy, cmd.TenantID, now)
	if err != nil {
		return ReserveOrderStockResult{}, fmt.Errorf("reserve order stock: %w", err)
	}
	release := releaseStep{batches: h.batches, movements: h.movements, ledger: h.ledger, now: h.now, newMovementID: h.newMovementID}
	var res ReserveOrderStockResult
	err = h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		// A request replaces the hold the order still has (it asks for another batch because that one may not be
		// sold any more); a first request finds none. Released first, so the plan sees those units.
		if _, err := release.release(ctx, cmd.TenantID, cmd.OrderID, cmd.ActorMembershipID, "replaced by a new reservation request"); err != nil {
			return err
		}
		plan, shortfalls, err := h.plan(ctx, cmd, w)
		if err != nil {
			return err
		}
		if len(shortfalls) > 0 {
			// A batch waiting for its expiry or MRP is named in the answer.
			gap, gerr := h.gapOf(ctx, cmd.TenantID, shortfalls, w.MinSellable)
			res = ReserveOrderStockResult{Shortfalls: shortfalls, Gap: gap, GapUnknown: gerr}
			v, err := h.policy.ReadPolicy(ctx, cmd.TenantID)
			if err != nil {
				return fmt.Errorf("reserve order stock: read the company policy: %w", err)
			}
			// policy-reads: fulfilment.hold_keeps_available
			if v.Policy.Fulfilment.HoldKeepsAvailable {
				if _, err := h.hold(ctx, cmd, plan, now); err != nil {
					return err
				}
			}
			return h.refuseShort(ctx, cmd, shortfalls, gap, now)
		}
		res = ReserveOrderStockResult{Reserved: true}
		return h.apply(ctx, cmd, plan, now)
	})
	if errors.Is(err, errAlreadyDecided) {
		_, res, err = h.decided(ctx, cmd)
		return res, err
	}
	if err != nil {
		return ReserveOrderStockResult{}, err
	}
	return res, nil
}

// decided reports whether the request is in the ledger already, with the result that answers it: held or short by a
// prior delivery (the recorded answer is sent again), or voided by the order's return to quotation (no answer).
func (h ReserveOrderStockHandler) decided(ctx context.Context, cmd ReserveOrderStockCommand) (bool, ReserveOrderStockResult, error) {
	prior, err := h.requests.GetByID(ctx, cmd.TenantID, stockrequest.ID(cmd.RequestID.String()))
	switch {
	case errors.Is(err, stockrequest.ErrNotFound):
		return false, ReserveOrderStockResult{}, nil
	case err != nil:
		return false, ReserveOrderStockResult{}, fmt.Errorf("reserve order stock: read the request ledger: %w", err)
	case prior.Reason() == stockrequest.ReasonOrderReopened:
		return true, ReserveOrderStockResult{Voided: true}, nil
	}
	res := ReserveOrderStockResult{AlreadyReserved: prior.Outcome() == stockrequest.OutcomeDone}
	if bytes.Equal(prior.Answer(), emptyAnswer) {
		return true, res, nil
	}
	answer, err := answerOf(prior)
	if err != nil {
		return false, ReserveOrderStockResult{}, fmt.Errorf("reserve order stock: %w", err)
	}
	if failed, ok := answer.(integrationevents.StockReservationFailedV1); ok {
		res.Shortfalls = failed.Shortfalls
	}
	if err := h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		return h.enqueuer.EnqueueInTx(ctx, answer)
	}); err != nil {
		return false, ReserveOrderStockResult{}, fmt.Errorf("reserve order stock: answer again: %w", err)
	}
	return true, res, nil
}

// record writes the request's decision with its answer and enqueues the answer, on the deciding transaction. reason
// is empty when the stock is held.
func (h ReserveOrderStockHandler) record(ctx context.Context, cmd ReserveOrderStockCommand, reason stockrequest.Reason, answer integrationevents.Event, now time.Time) error {
	raw, err := json.Marshal(answer)
	if err != nil {
		return fmt.Errorf("reserve order stock: encode the answer: %w", err)
	}
	id := stockrequest.ID(cmd.RequestID.String())
	var row *stockrequest.Request
	if reason == "" {
		row, err = stockrequest.NewDone(id, cmd.TenantID, stockrequest.KindOrderReservation, cmd.OrderID, raw, cmd.ActorMembershipID, now)
	} else {
		row, err = stockrequest.NewRefused(id, cmd.TenantID, stockrequest.KindOrderReservation, cmd.OrderID, reason, raw, cmd.ActorMembershipID, now)
	}
	if err != nil {
		return fmt.Errorf("reserve order stock: %w", err)
	}
	if err := h.requests.Add(ctx, row); err != nil {
		if errors.Is(err, stockrequest.ErrAlreadyDecided) {
			return errAlreadyDecided
		}
		return fmt.Errorf("reserve order stock: record the decision: %w", err)
	}
	return h.enqueuer.EnqueueInTx(ctx, answer)
}

// refuseShort decides the request refused stock_short, on the caller's transaction: nothing is reserved.
func (h ReserveOrderStockHandler) refuseShort(ctx context.Context, cmd ReserveOrderStockCommand, shortfalls []integrationevents.ReservationShortfall, gap *completeness.MissingError, now time.Time) error {
	orderID, tenantID, err := claimsOf(cmd)
	if err != nil {
		return err
	}
	evt := integrationevents.StockReservationFailedV1{
		OrderID:              orderID,
		TenantIDClaim:        tenantID,
		ReservationRequestID: cmd.RequestID,
		Shortfalls:           shortfalls,
		FailedAtUTC:          now.UTC(),
	}
	if gap != nil {
		evt.Gap = &integrationevents.ReservationGap{BatchID: uuidOf(gap.RecordID), BatchNumber: gap.RecordName, Field: gap.Field}
	}
	return h.record(ctx, cmd, stockrequest.ReasonStockShort, evt, now)
}

// claimsOf is the command's order and company ids, as the answer carries them.
func claimsOf(cmd ReserveOrderStockCommand) (orderID, tenantID uuid.UUID, err error) {
	orderID, err = uuid.Parse(cmd.OrderID)
	if err != nil {
		return uuid.Nil, uuid.Nil, fmt.Errorf("reserve order stock: parse order id %q: %w", cmd.OrderID, err)
	}
	tenantID, err = uuid.Parse(cmd.TenantID.String())
	if err != nil {
		return uuid.Nil, uuid.Nil, fmt.Errorf("reserve order stock: parse tenant id: %w", err)
	}
	return orderID, tenantID, nil
}

// reservedOf is the held answer of a plan whose batches are held.
func reservedOf(cmd ReserveOrderStockCommand, plan []allocation, now time.Time) (integrationevents.OrderStockReservedV1, error) {
	orderID, tenantID, err := claimsOf(cmd)
	if err != nil {
		return integrationevents.OrderStockReservedV1{}, err
	}
	out := integrationevents.OrderStockReservedV1{
		TenantIDClaim: tenantID, OrderID: orderID, ReservationRequestID: cmd.RequestID, ReservedAtUTC: now.UTC(),
		Allocations: make([]integrationevents.ReservedAllocation, 0, len(plan)),
	}
	for _, a := range plan {
		line := integrationevents.ReservedAllocation{
			ProductID:        uuidOf(a.productID.String()),
			BatchID:          uuidOf(a.batchID.String()),
			BatchNumber:      a.held.BatchNumber(),
			ExpiryMonth:      expiry.PrintedMonth(a.held.ExpiryDate()),
			ManufacturerName: a.held.ManufacturerName(),
			Quantity:         a.quantity,
		}
		if made := a.held.ManufactureDate(); !made.IsZero() {
			line.ManufacturedOn = made.Format(time.DateOnly)
		}
		line.MRPPaise, _ = a.held.MRPPaise()
		out.Allocations = append(out.Allocations, line)
	}
	return out, nil
}

// plan computes the FEFO allocation for every line. Reads take no lock; the
// ApplyMovement guard in apply re-validates against locked
// state, so a TOCTOU race rolls back and redelivery re-plans. Returns either a
// full plan (shortfalls empty) or the shortfalls with the plan for what is there. A batch whose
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
	return plan, shortfalls, nil
}

// apply reserves every planned allocation and records the held answer on the caller's tenant tx — all-or-nothing.
func (h ReserveOrderStockHandler) apply(ctx context.Context, cmd ReserveOrderStockCommand, plan []allocation, now time.Time) error {
	held, err := h.hold(ctx, cmd, plan, now)
	if err != nil {
		return err
	}
	answered := slices.Clone(plan)
	for i := range answered {
		answered[i].held = held[answered[i].batchID]
	}
	answer, err := reservedOf(cmd, answered, now)
	if err != nil {
		return err
	}
	// The request's key is the request id: a reserve decided meanwhile (a concurrent redelivery, or the reopen's
	// void, which inserts the same key) conflicts here and the whole reserve rolls back.
	return h.record(ctx, cmd, "", answer, now)
}

// hold reserves the planned units on the caller's tenant tx and returns the batches as it left them.
// Accepted exception to one aggregate, one lock per transaction: an order's batches are held together or not at all, so
// several batch aggregates are locked here, always in batch-id order.
func (h ReserveOrderStockHandler) hold(ctx context.Context, cmd ReserveOrderStockCommand, plan []allocation, now time.Time) (map[batch.ID]*batch.Batch, error) {
	ref := cmd.OrderID
	reason := truncateReason("order reservation: " + cmd.OrderID)
	// The window is resolved AGAIN inside the transaction: the plan was made before it,
	// and the business day or the company rule may have moved since (review S6). A batch
	// that is no longer sellable is refused (the retry plans again and sees the shortfall).
	w, werr := saleWindow(ctx, h.policy, cmd.TenantID, h.now())
	if werr != nil {
		return nil, fmt.Errorf("reserve order stock: %w", werr)
	}
	today := w.Today
	// Batch locks are taken in batch-id order, the order the release and the shipment use
	// (lockedOrderHold), so a reserve and a dispatch sharing two batches queue instead of
	// deadlocking. The plan is by line, then FEFO; a copy is sorted, the plan is not changed.
	ordered := slices.Clone(plan)
	slices.SortStableFunc(ordered, func(x, y allocation) int { return cmp.Compare(x.batchID, y.batchID) })
	held := make(map[batch.ID]*batch.Batch, len(ordered))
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
			return nil, fmt.Errorf("reserve order stock: reserve batch %s: %w", a.batchID, updErr)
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
			return nil, fmt.Errorf("reserve order stock: construct movement: %w", merr)
		}
		if aerr := h.movements.Add(ctx, m); aerr != nil {
			return nil, fmt.Errorf("reserve order stock: persist movement: %w", aerr)
		}
		held[a.batchID] = loaded
	}
	return held, nil
}

// gapOf names a batch that holds free units of the first short product that has one but lacks its
// number, an expiry or an MRP: FEFO never offers such a batch (the invoice would refuse it), so it is the gap
// that stopped the order. nil when no short product has one (the stock is simply not there).
func (h ReserveOrderStockHandler) gapOf(ctx context.Context, tenantID tenancy.ID, shortfalls []integrationevents.ReservationShortfall, minSellable time.Time) (*completeness.MissingError, error) {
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

// truncateReason caps a composed reason at stockmovement.ReasonMaxLength characters.
func truncateReason(s string) string {
	return textlimit.Cut(s, stockmovement.ReasonMaxLength, stockmovement.ReasonMaxLength*utf8.UTFMax)
}
