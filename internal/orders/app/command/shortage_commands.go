package command

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/gsttax"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// ApplyShortageChoiceCommand says what is done with a short confirmed order: refuse, partial_backorder or
// partial_reduce (holding it is doing nothing). Reason is why a partial_reduce cut it.
type ApplyShortageChoiceCommand struct {
	TenantID tenancy.ID
	OrderID  order.ID
	Choice   string
	Reason   string
	By       memberid.ID
}

// ApplyShortageChoiceResult names the backorder a partial_backorder made ("" for the other choices).
type ApplyShortageChoiceResult struct{ BackorderID order.ID }

// ApplyShortageChoiceHandler applies one of the company's allowed choices to a short order.
type ApplyShortageChoiceHandler struct {
	uow          pg.UnitOfWork
	orders       order.Repository
	numbers      documentnumber.Allocator
	policy       PolicyReader
	newOrderID   func() order.ID
	newRequestID func() string
	now          func() time.Time
}

// NewApplyShortageChoiceHandler wires the handler; every dependency is required.
func NewApplyShortageChoiceHandler(uow pg.UnitOfWork, orders order.Repository, numbers documentnumber.Allocator,
	policy PolicyReader, newOrderID func() order.ID, newRequestID func() string, now func() time.Time,
) ApplyShortageChoiceHandler {
	if uow == nil || orders == nil || numbers == nil || policy == nil || newOrderID == nil || newRequestID == nil || now == nil {
		panic("command: NewApplyShortageChoiceHandler requires every dependency")
	}
	return ApplyShortageChoiceHandler{uow: uow, orders: orders, numbers: numbers, policy: policy, newOrderID: newOrderID, newRequestID: newRequestID, now: now}
}

// Handle applies the choice. A choice the company does not allow is [order.ErrShortageChoiceNotAllowed].
func (h ApplyShortageChoiceHandler) Handle(ctx context.Context, cmd ApplyShortageChoiceCommand) (ApplyShortageChoiceResult, error) {
	var result ApplyShortageChoiceResult
	if cmd.TenantID == "" || cmd.OrderID == "" {
		return result, fmt.Errorf("orders shortage_choice: %w: the company and the order are required", order.ErrInvalid)
	}
	p, err := h.policy.ReadPolicy(ctx, cmd.TenantID)
	if err != nil {
		return result, fmt.Errorf("orders shortage_choice: read policy: %w", err)
	}
	// policy-reads: fulfilment.shortage_allowed
	if cmd.Choice == commercepolicy.ShortageHold || !slices.Contains(p.Policy.Fulfilment.ShortageAllowed, cmd.Choice) {
		return result, fmt.Errorf("orders shortage_choice %q: %w", cmd.Choice, order.ErrShortageChoiceNotAllowed)
	}
	err = h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		var backorder *order.Order
		if err := h.orders.UpdateByID(ctx, cmd.TenantID, cmd.OrderID, func(o *order.Order) (bool, error) {
			now := h.now().UTC()
			in := order.CutInput{Actor: cmd.By, Now: now, ReservationRequestID: h.newRequestID(), TaxRule: gsttax.Sales{}}
			switch cmd.Choice {
			case commercepolicy.ShortageRefuse:
				return true, o.RefuseShort(h.newRequestID(), cmd.By, now)
			case commercepolicy.ShortagePartialReduce:
				return true, o.ReduceToAvailable(cmd.Reason, in)
			default:
				seq, err := h.numbers.Allocate(ctx, cmd.TenantID, documentnumber.KindSalesOrder)
				if err != nil {
					return false, fmt.Errorf("allocate number: %w", err)
				}
				backorder, err = o.ShipAvailable(h.newOrderID(), seq, in)
				return err == nil, err
			}
		}); err != nil {
			return err
		}
		if backorder == nil {
			return nil
		}
		if err := h.orders.Add(ctx, backorder); err != nil {
			return fmt.Errorf("add backorder: %w", err)
		}
		result.BackorderID = backorder.ID()
		return nil
	})
	if err != nil {
		return ApplyShortageChoiceResult{}, fmt.Errorf("orders shortage_choice: %w", err)
	}
	return result, nil
}
