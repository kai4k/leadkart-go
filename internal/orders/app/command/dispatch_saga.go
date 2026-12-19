package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/dispatchrequest"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// dispatchSaga is what the three handlers share: one tenant transaction over the order and the
// dispatch-request ledger (two aggregates of this module), and the answer they enqueue.
type dispatchSaga struct {
	uow      pg.TenantUnitOfWork
	orders   order.Repository
	requests dispatchrequest.Repository
	events   OutboxEnqueuer
	now      func() time.Time
}

func newDispatchSaga(uow pg.TenantUnitOfWork, orders order.Repository, requests dispatchrequest.Repository,
	events OutboxEnqueuer, now func() time.Time,
) dispatchSaga {
	if uow == nil || orders == nil || requests == nil || events == nil || now == nil {
		panic("command: the dispatch saga handlers require every dependency")
	}
	return dispatchSaga{uow: uow, orders: orders, requests: requests, events: events, now: now}
}

// answer enqueues the ledger row's current answer: started, dispatched or refused. A new message id each
// time; the receivers' state guards absorb a repeat.
func (s dispatchSaga) answer(ctx context.Context, r *dispatchrequest.Request) error {
	tid, err := uuid.Parse(r.TenantID().String())
	if err != nil {
		return fmt.Errorf("orders dispatch saga: tenant id: %w", err)
	}
	oid, err := uuid.Parse(r.OrderID().String())
	if err != nil {
		return fmt.Errorf("orders dispatch saga: order id: %w", err)
	}
	note, err := uuid.Parse(r.ConsignmentNoteID())
	if err != nil {
		return fmt.Errorf("orders dispatch saga: consignment note id: %w", err)
	}
	attempt, err := uuid.Parse(r.ID().String())
	if err != nil {
		return fmt.Errorf("orders dispatch saga: attempt id: %w", err)
	}
	by, err := uuid.Parse(r.RequestedBy().String())
	if err != nil {
		return fmt.Errorf("orders dispatch saga: requested by: %w", err)
	}
	at := s.now().UTC()
	var ev integrationevents.Event
	switch r.Status() {
	case dispatchrequest.StatusStarted:
		items := make([]integrationevents.DispatchItem, 0, len(r.Items()))
		for _, it := range r.Items() {
			pid, perr := uuid.Parse(it.ProductID)
			if perr != nil {
				return fmt.Errorf("orders dispatch saga: product id: %w", perr)
			}
			items = append(items, integrationevents.DispatchItem{ProductID: pid, Quantity: it.Quantity})
		}
		ev = integrationevents.OrderDispatchStartedV1{
			OrderID: oid, ConsignmentNoteID: note, AttemptID: attempt, Items: items,
			RequestedByMembership: by, TenantIDClaim: tid, OccurredAtUTC: at,
		}
	case dispatchrequest.StatusDispatched:
		ev = integrationevents.OrderDispatchedV1{
			OrderID: oid, ConsignmentNoteID: note, AttemptID: attempt,
			DispatchedByMembership: by, TenantIDClaim: tid, OccurredAtUTC: at,
		}
	case dispatchrequest.StatusRefused:
		ev = integrationevents.OrderDispatchRefusedV1{
			OrderID: oid, ConsignmentNoteID: note, AttemptID: attempt, Reason: r.Reason().String(),
			TenantIDClaim: tid, OccurredAtUTC: at,
		}
	default:
		return fmt.Errorf("orders dispatch saga: unknown ledger status %q", r.Status())
	}
	return s.events.EnqueueInTx(ctx, ev)
}

// settle runs a step on a request still in the ledger as started, in one tenant transaction: apply
// changes the order, then the ledger row is settled by mark, then the answer is enqueued. A request
// already settled is answered again and changes nothing; an unknown one is [dispatchrequest.ErrNotFound]
// (it cannot happen: Orders' own start wrote the row before Inventory was asked).
func (s dispatchSaga) settle(ctx context.Context, tenantID tenant.ID, attempt dispatchrequest.ID,
	apply func(o *order.Order, req *dispatchrequest.Request, now time.Time) error,
	mark func(r *dispatchrequest.Request, now time.Time) error,
) error {
	return s.uow.WithinTenantTx(ctx, tenantID.String(), func(ctx context.Context) error {
		var settled *dispatchrequest.Request
		// The ledger row is locked once, first; the mutated row is what the answer is made from.
		err := s.requests.UpdateByID(ctx, tenantID, attempt, func(req *dispatchrequest.Request) (bool, error) {
			settled = req
			if req.Status() != dispatchrequest.StatusStarted {
				return false, nil
			}
			now := s.now().UTC()
			if err := s.orders.UpdateByID(ctx, tenantID, req.OrderID(), func(o *order.Order) (bool, error) {
				if err := apply(o, req, now); err != nil {
					return false, err
				}
				return true, nil
			}); err != nil {
				return false, fmt.Errorf("update order: %w", err)
			}
			return true, mark(req, now)
		})
		if err != nil {
			return fmt.Errorf("orders dispatch saga: settle request: %w", err)
		}
		return s.answer(ctx, settled)
	})
}

// ----- StartDispatch ---------------------------------------------------------

// StartDispatchCommand is Dispatch's request: attempt AttemptID of note ConsignmentNoteID asks to ship
// OrderID, pressed by RequestedBy.
type StartDispatchCommand struct {
	TenantID          tenant.ID
	AttemptID         dispatchrequest.ID
	OrderID           order.ID
	ConsignmentNoteID string
	RequestedBy       membership.ID
}

// DispatchGateJudger says whether the company's dispatch rule lets an order's goods leave, on the money received for it.
type DispatchGateJudger interface {
	DispatchMet(ctx context.Context, tid tenant.ID, o *order.Order) (bool, error)
}

// StartDispatchHandler answers a dispatch request (`dispatch.consignment_dispatch_requested.v1`): it
// locks an invoiced order (dispatching) and hands its confirmed items to Inventory, or refuses. Either
// way the decision is written to the ledger first; a request already in it is answered again, so a stale
// request redelivered later is never accepted.
type StartDispatchHandler struct {
	dispatchSaga
	money MoneyLocker
	gate  DispatchGateJudger
}

// NewStartDispatchHandler wires the handler; every dependency is required.
func NewStartDispatchHandler(uow pg.TenantUnitOfWork, orders order.Repository, requests dispatchrequest.Repository,
	money MoneyLocker, gate DispatchGateJudger, events OutboxEnqueuer, now func() time.Time,
) StartDispatchHandler {
	if money == nil || gate == nil {
		panic("command: NewStartDispatchHandler requires the money lock and the dispatch gate")
	}
	return StartDispatchHandler{dispatchSaga: newDispatchSaga(uow, orders, requests, events, now), money: money, gate: gate}
}

// gateRefusal judges the company's dispatch rule on the order's money: a plain read in the caller's transaction,
// under the order's lock and then the customer's money lock (the confirm's order), so no money moves while it is judged.
func (h StartDispatchHandler) gateRefusal(ctx context.Context, tid tenant.ID, o *order.Order) (dispatchrequest.Reason, error) {
	// policy-reads: payment.dispatch_gate
	if err := h.money.LockMoney(ctx, tid, o.CustomerLeadID().String()); err != nil {
		return "", fmt.Errorf("lock the customer's money: %w", err)
	}
	met, err := h.gate.DispatchMet(ctx, tid, o)
	if err != nil {
		return "", fmt.Errorf("judge the dispatch gate: %w", err)
	}
	if !met {
		return dispatchrequest.ReasonPaymentGateNotMet, nil
	}
	return "", nil
}

// Handle runs the decision in one tenant transaction. A domain refusal is an answer, not an error.
func (h StartDispatchHandler) Handle(ctx context.Context, cmd StartDispatchCommand) error {
	return h.uow.WithinTenantTx(ctx, cmd.TenantID.String(), func(ctx context.Context) error {
		prior, err := h.requests.GetByID(ctx, cmd.TenantID, cmd.AttemptID)
		if err == nil {
			return h.answer(ctx, prior)
		}
		if !errors.Is(err, dispatchrequest.ErrNotFound) {
			return fmt.Errorf("orders start_dispatch: read request: %w", err)
		}
		now := h.now().UTC()
		in := dispatchrequest.Input{
			ID: cmd.AttemptID, TenantID: cmd.TenantID, OrderID: cmd.OrderID, ConsignmentNoteID: cmd.ConsignmentNoteID,
			RequestedBy: cmd.RequestedBy, Now: now,
		}
		var reason dispatchrequest.Reason
		err = h.orders.UpdateByID(ctx, cmd.TenantID, cmd.OrderID, func(o *order.Order) (bool, error) {
			items := confirmedItems(o)
			switch {
			case o.State() != order.StateInvoiced:
				reason = notInvoicedReason(o)
			case len(items) == 0:
				reason = dispatchrequest.ReasonOrderStockMismatch
			default:
				var err error
				if reason, err = h.gateRefusal(ctx, cmd.TenantID, o); err != nil || reason != "" {
					return false, err
				}
				if err := o.StartDispatch(cmd.RequestedBy, now); err != nil {
					return false, err
				}
				in.Items = items
				return true, nil
			}
			return false, nil
		})
		if errors.Is(err, order.ErrNotFound) {
			reason, err = dispatchrequest.ReasonOrderNotInvoiced, nil
		}
		if err != nil {
			return fmt.Errorf("orders start_dispatch: %w", err)
		}
		var req *dispatchrequest.Request
		if reason == "" {
			req, err = dispatchrequest.NewStarted(in)
		} else {
			req, err = dispatchrequest.NewRefused(in, reason)
		}
		if err != nil {
			return fmt.Errorf("orders start_dispatch: %w", err)
		}
		if err := h.requests.Add(ctx, req); err != nil {
			return fmt.Errorf("orders start_dispatch: record request: %w", err)
		}
		return h.answer(ctx, req)
	})
}

// notInvoicedReason is the refusal for an order that is not invoiced: no invoice yet answers
// order_not_invoiced; an order with an invoice in a state goods do not leave from (cancelled, dispatching,
// dispatched or later) answers order_not_dispatchable, as the single-transaction dispatch did.
func notInvoicedReason(o *order.Order) dispatchrequest.Reason {
	if o.State() == order.StateCancelled || o.InvoiceID() != "" {
		return dispatchrequest.ReasonOrderNotDispatchable
	}
	return dispatchrequest.ReasonOrderNotInvoiced
}

// confirmedItems is the order's confirmed quantity per product, as the ledger and Inventory take it.
func confirmedItems(o *order.Order) []dispatchrequest.Item {
	per := o.ConfirmedPerProduct()
	out := make([]dispatchrequest.Item, len(per))
	for i, p := range per {
		out[i] = dispatchrequest.Item{ProductID: p.ProductID, Quantity: p.Quantity}
	}
	return out
}

// ----- ConfirmDispatch -------------------------------------------------------

// ConfirmDispatchCommand is Inventory's answer that the stock shipped (`inventory.order_stock_shipped.v1`).
type ConfirmDispatchCommand struct {
	TenantID  tenant.ID
	AttemptID dispatchrequest.ID
}

// ConfirmDispatchHandler completes a started attempt: the order dispatched (dispatchedAt stamped, the
// note attached), the ledger row dispatched, and OrderDispatchedV1 enqueued. A settled request is
// answered again; an unknown one is an error.
type ConfirmDispatchHandler struct{ dispatchSaga }

// NewConfirmDispatchHandler wires the handler; every dependency is required.
func NewConfirmDispatchHandler(uow pg.TenantUnitOfWork, orders order.Repository, requests dispatchrequest.Repository,
	events OutboxEnqueuer, now func() time.Time,
) ConfirmDispatchHandler {
	return ConfirmDispatchHandler{newDispatchSaga(uow, orders, requests, events, now)}
}

// Handle confirms the attempt in one tenant transaction.
func (h ConfirmDispatchHandler) Handle(ctx context.Context, cmd ConfirmDispatchCommand) error {
	err := h.settle(ctx, cmd.TenantID, cmd.AttemptID,
		func(o *order.Order, req *dispatchrequest.Request, now time.Time) error {
			return o.ConfirmDispatch(req.ConsignmentNoteID(), req.RequestedBy(), now)
		},
		func(r *dispatchrequest.Request, now time.Time) error { return r.MarkDispatched(now) })
	if err != nil {
		return fmt.Errorf("orders confirm_dispatch: %w", err)
	}
	return nil
}

// ----- ReverseDispatch -------------------------------------------------------

// ReverseDispatchCommand is Inventory's refusal (`inventory.order_stock_ship_refused.v1`) with its reason code.
type ReverseDispatchCommand struct {
	TenantID  tenant.ID
	AttemptID dispatchrequest.ID
	Reason    dispatchrequest.Reason
}

// ReverseDispatchHandler compensates a started attempt: the order back to invoiced, the ledger row
// refused with Inventory's reason, and OrderDispatchRefusedV1 enqueued. A settled request is answered
// again; an unknown one is an error.
type ReverseDispatchHandler struct{ dispatchSaga }

// NewReverseDispatchHandler wires the handler; every dependency is required.
func NewReverseDispatchHandler(uow pg.TenantUnitOfWork, orders order.Repository, requests dispatchrequest.Repository,
	events OutboxEnqueuer, now func() time.Time,
) ReverseDispatchHandler {
	return ReverseDispatchHandler{newDispatchSaga(uow, orders, requests, events, now)}
}

// Handle reverses the attempt in one tenant transaction.
func (h ReverseDispatchHandler) Handle(ctx context.Context, cmd ReverseDispatchCommand) error {
	err := h.settle(ctx, cmd.TenantID, cmd.AttemptID,
		func(o *order.Order, req *dispatchrequest.Request, now time.Time) error {
			return o.ReverseDispatch(req.RequestedBy(), now)
		},
		func(r *dispatchrequest.Request, now time.Time) error { return r.MarkRefused(cmd.Reason, now) })
	if err != nil {
		return fmt.Errorf("orders reverse_dispatch: %w", err)
	}
	return nil
}
