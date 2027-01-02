package command

import (
	"context"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

// AmendOrderCommand replaces the lines of an order that is not packed yet. The lines are priced as a quotation's are;
// ApproverRank is the caller's, for the discount they may give.
type AmendOrderCommand struct {
	TenantID        tenancy.ID
	OrderID         order.ID
	Items           []QuotationLine
	MayOverrideRate bool
	ApproverRank    *int
	By              memberid.ID
}

// AmendOrderHandler prices the new lines and puts them on the order.
type AmendOrderHandler struct {
	uow          pg.UnitOfWork
	orders       order.Repository
	prices       CatalogReader
	policy       PolicyReader
	lists        PriceListReader
	schemes      SchemeReader
	newRequestID func() string
	now          func() time.Time
}

// NewAmendOrderHandler wires the handler; lists and schemes may be nil (a company without them).
func NewAmendOrderHandler(uow pg.UnitOfWork, orders order.Repository, prices CatalogReader, policy PolicyReader,
	lists PriceListReader, schemes SchemeReader, newRequestID func() string, now func() time.Time,
) AmendOrderHandler {
	if uow == nil || orders == nil || prices == nil || policy == nil || newRequestID == nil || now == nil {
		panic("command: NewAmendOrderHandler requires every dependency")
	}
	return AmendOrderHandler{uow: uow, orders: orders, prices: prices, policy: policy, lists: lists, schemes: schemes, newRequestID: newRequestID, now: now}
}

// Handle amends the order. A discount above the caller's limit that the order does not already give on that product is
// [quotation.ErrDiscountApprovalRequired].
func (h AmendOrderHandler) Handle(ctx context.Context, cmd AmendOrderCommand) error {
	if cmd.TenantID == "" || cmd.OrderID == "" {
		return fmt.Errorf("orders amend_order: %w: the company and the order are required", order.ErrInvalid)
	}
	// An order's customer never changes, so the lines are priced before the transaction (other modules' reads).
	current, err := h.orders.GetByID(ctx, cmd.TenantID, cmd.OrderID)
	if err != nil {
		return fmt.Errorf("orders amend_order: %w", err)
	}
	now, lead := h.now().UTC(), current.CustomerLeadID().String()
	items, p, err := priceLines(ctx, h.prices, h.policy, h.lists, cmd.TenantID, lead, cmd.Items, cmd.MayOverrideRate, now)
	if err != nil {
		return fmt.Errorf("orders amend_order: %w", err)
	}
	if err := applySchemes(ctx, h.schemes, p, cmd.TenantID, lead, cmd.Items, items, now); err != nil {
		return fmt.Errorf("orders amend_order: %w", err)
	}
	// policy-reads: approvals.discount_limit_bps.default approvals.discount_limit_bps.team_lead approvals.discount_limit_bps.manager approvals.discount_limit_bps.senior_manager
	limit := p.Policy.DiscountLimitBps(cmd.ApproverRank)
	err = h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		return h.orders.UpdateByID(ctx, cmd.TenantID, cmd.OrderID, func(o *order.Order) (bool, error) {
			if err := checkAmendedDiscounts(o.ConfirmedItems(), items, limit); err != nil {
				return false, err
			}
			err := o.Amend(order.AmendInput{
				Items: items, Actor: cmd.By, Now: now, ReleaseRequestID: h.newRequestID(), TaxRule: salesTax,
			})
			return err == nil, err
		})
	})
	if err != nil {
		return fmt.Errorf("orders amend_order: %w", err)
	}
	return nil
}

// checkAmendedDiscounts refuses a line discounted above both the caller's limit and what the order already gives on
// that product (which somebody allowed to, or approved).
func checkAmendedDiscounts(before, after []quotation.LineItem, limitBps int) error {
	given := map[string]int{}
	for _, it := range before {
		given[it.ProductID] = max(given[it.ProductID], int(it.DiscountBps))
	}
	for _, it := range after {
		if int(it.DiscountBps) > max(limitBps, given[it.ProductID]) {
			return quotation.ErrDiscountApprovalRequired
		}
	}
	return nil
}
