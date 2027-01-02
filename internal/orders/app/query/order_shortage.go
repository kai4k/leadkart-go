package query

import (
	"context"
	"fmt"
	"slices"

	"github.com/leadkart/leadkart-go/internal/common/commercepolicy"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/documentnumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
)

// OrderRefView names another order.
type OrderRefView struct{ ID, NumberDisplay string }

// ShortageView is what may be done with a short confirmed order besides holding it: the choices the company allows, and
// the one it starts with ("" to hold).
type ShortageView struct {
	Choices []string
	Default string
}

// BackorderReader lists the orders cut from an order, oldest number first.
type BackorderReader interface {
	BackordersOf(ctx context.Context, tenantID tenancy.ID, id order.ID) ([]OrderRefView, error)
}

// WithBackorders wires the backorders the single order read links to.
func WithBackorders(r BackorderReader) Option {
	return func(s *settings) { s.backorders = r }
}

// orderRefOf names an order by its id and number.
func orderRefOf(id order.ID, numberSeq int64) OrderRefView {
	return OrderRefView{ID: id.String(), NumberDisplay: documentnumber.Format(documentnumber.KindSalesOrder, numberSeq)}
}

// linkSplit fills the order a backorder was cut from, the backorders cut from an order and, for a short order, what may
// be done with it.
func (h GetOrderHandler) linkSplit(ctx context.Context, tid tenancy.ID, o *order.Order, v *OrderView) error {
	if parent := o.BackorderOf(); parent != "" {
		p, err := h.orders.GetByID(ctx, tid, parent)
		if err != nil {
			return fmt.Errorf("read the order this is a backorder of: %w", err)
		}
		ref := orderRefOf(p.ID(), p.NumberSeq())
		v.BackorderOf = &ref
	}
	if h.backorders != nil {
		refs, err := h.backorders.BackordersOf(ctx, tid, o.ID())
		if err != nil {
			return fmt.Errorf("read the backorders: %w", err)
		}
		v.Backorders = refs
	}
	if h.policy == nil || o.State() != order.StateConfirmed || o.StockState() != order.StockShort {
		return nil
	}
	p, err := h.policy.ReadPolicy(ctx, tid)
	if err != nil {
		return fmt.Errorf("read policy: %w", err)
	}
	// policy-reads: fulfilment.shortage_allowed fulfilment.shortage_default
	f := p.Policy.Fulfilment
	choices := slices.DeleteFunc(slices.Clone(f.ShortageAllowed), func(c string) bool {
		return c == commercepolicy.ShortageHold || (c == commercepolicy.ShortageRefuse && o.BackorderOf() != "")
	})
	v.Shortage = &ShortageView{Choices: choices}
	if slices.Contains(choices, f.ShortageDefault) {
		v.Shortage.Default = f.ShortageDefault
	}
	return nil
}
