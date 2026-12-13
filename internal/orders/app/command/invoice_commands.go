package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/identity/domain/membership"
	"github.com/leadkart/leadkart-go/internal/identity/domain/tenant"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
)

// InvoiceOrderCommand advances packed → invoiced: it allocates a gapless
// invoice number, mints the Invoice from the order's frozen snapshot, and links
// it back onto the Order — all in ONE UoW tx so the number, the invoice row,
// and the order transition commit (or roll back) together (ADR 0063 §3).
type InvoiceOrderCommand struct {
	TenantID           tenant.ID
	OrderID            order.ID
	IssuedByMembership membership.ID
}

// InvoiceOrderResult returns the new invoice ID + its display number.
type InvoiceOrderResult struct {
	InvoiceID     invoice.ID
	NumberDisplay string
}

// InvoiceOrderHandler runs the invoicing flow.
type InvoiceOrderHandler struct {
	uow          pg.UnitOfWork
	orders       order.Repository
	invoices     invoice.Repository
	allocator    invoicenumber.Allocator
	stock        StockExpiryChecker
	heldGaps     HeldStockInvoiceGapReader
	parties      SupplyStatesReader
	terms        InvoiceTermsReader
	now          func() time.Time
	newInvoiceID func() invoice.ID
}

// InvoiceOrderDeps are what an invoice is checked against before it is issued: the batches the order
// holds (their expiry, stock; their MRP, mrp) and the parties as they are recorded now (parties).
type InvoiceOrderDeps struct {
	Stock    StockExpiryChecker
	HeldGaps HeldStockInvoiceGapReader
	Parties  SupplyStatesReader
	Terms    InvoiceTermsReader
}

// NewInvoiceOrderHandler wires the handler. Every dep is required: the invoice is issued by an event
// that can arrive after the printed month of a held batch has ended, or after the company or the
// customer lost a field invoicing needs, so the guards run here (auto-invoice, the manual route and
// the consignment saga's ensure-invoiced all pass through this handler).
func NewInvoiceOrderHandler(
	uow pg.UnitOfWork, orders order.Repository, invoices invoice.Repository,
	allocator invoicenumber.Allocator, deps InvoiceOrderDeps, now func() time.Time, newInvoiceID func() invoice.ID,
) InvoiceOrderHandler {
	if deps.Stock == nil || deps.HeldGaps == nil || deps.Parties == nil || deps.Terms == nil {
		panic("command: NewInvoiceOrderHandler stock, MRP, parties and invoice terms required")
	}
	if now == nil {
		panic("NewInvoiceOrderHandler requires a clock")
	}
	return InvoiceOrderHandler{
		uow: uow, orders: orders, invoices: invoices, allocator: allocator, stock: deps.Stock, heldGaps: deps.HeldGaps,
		parties: deps.Parties, terms: deps.Terms, now: now, newInvoiceID: newInvoiceID,
	}
}

// Handle mints the invoice + attaches it, atomically. Before it does, in this order: the company has
// its GSTIN and state, the buyer its state, every held batch an MRP (each a [*completeness.MissingError]
// of invoicing), and no held batch is past its printed expiry ([order.ErrStockExpired]).
func (h InvoiceOrderHandler) Handle(ctx context.Context, cmd InvoiceOrderCommand) (InvoiceOrderResult, error) {
	if cmd.TenantID == "" {
		return InvoiceOrderResult{}, errors.New("orders invoice_order: tenant id required")
	}
	// Identity reads on a connection of its own: asked before the transaction takes one.
	seller, err := h.parties.Seller(ctx, cmd.TenantID)
	if err != nil {
		return InvoiceOrderResult{}, fmt.Errorf("orders invoice_order: read the company: %w", err)
	}
	var result InvoiceOrderResult
	err = h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		now := h.now().UTC()
		return h.orders.UpdateByID(ctx, cmd.TenantID, cmd.OrderID, func(o *order.Order) (bool, error) {
			if err := h.check(ctx, cmd, seller, o); err != nil {
				return false, err
			}
			num, err := h.allocator.Allocate(ctx, cmd.TenantID, invoicenumber.FromDate(now), invoicenumber.KindInvoice)
			if err != nil {
				return false, fmt.Errorf("allocate number: %w", err)
			}
			// The due date is written once, here: the invoice's business date plus the credit terms the
			// order was confirmed under (its own, the customer's, or the company default). A later change
			// of terms never rewrites it.
			termsDays, offset, err := h.terms.InvoiceTerms(ctx, cmd.TenantID)
			if err != nil {
				return false, fmt.Errorf("read invoice terms: %w", err)
			}
			if t := o.CreditTermsDays(); t != nil {
				termsDays = *t
			}
			inv, err := invoice.New(invoice.NewInput{
				TermsDays:            termsDays,
				DueOn:                expiry.BusinessDay(now, offset).AddDate(0, 0, termsDays),
				ID:                   h.newInvoiceID(),
				TenantID:             cmd.TenantID,
				OrderID:              o.ID(),
				Number:               num,
				LineItems:            o.ConfirmedItems(),
				TaxBasis:             o.TaxBasis(),
				Totals:               o.Totals(),
				TaxRule:              salesTax, // the invoice checks the order's figures and builds its per-HSN summary
				IssuedAt:             now,
				IssuedByMembershipID: cmd.IssuedByMembership,
			})
			if err != nil {
				return false, fmt.Errorf("construct invoice: %w", err)
			}
			if err := h.invoices.Add(ctx, inv); err != nil {
				return false, fmt.Errorf("add invoice: %w", err)
			}
			if err := o.AttachInvoice(inv.ID().String(), cmd.IssuedByMembership, now); err != nil {
				return false, fmt.Errorf("attach invoice: %w", err)
			}
			result = InvoiceOrderResult{InvoiceID: inv.ID(), NumberDisplay: num.String()}
			return true, nil
		})
	})
	if err != nil {
		return InvoiceOrderResult{}, fmt.Errorf("orders invoice_order: %w", err)
	}
	return result, nil
}

// check runs the guards of [InvoiceOrderHandler.Handle] on the locked order. The CRM and Inventory
// reads join this transaction through ctx: no second pooled connection is taken. The stock is asked
// after the order row is locked, inside the transaction that commits the invoice, so the month cannot
// end between the question and the commit; a consume that ran before the expiry has drained the hold,
// so its invoice still passes.
func (h InvoiceOrderHandler) check(ctx context.Context, cmd InvoiceOrderCommand, seller quotation.Seller, o *order.Order) error {
	buyer, err := h.parties.Buyer(ctx, cmd.TenantID, string(o.CustomerLeadID()))
	if err != nil {
		return fmt.Errorf("read the customer: %w", err)
	}
	if err := quotation.CheckInvoiceParties(seller, buyer); err != nil {
		return err
	}
	b, missing, err := h.heldGaps.HeldBatchMissingForInvoice(ctx, cmd.TenantID, cmd.OrderID)
	if err != nil {
		return fmt.Errorf("check the held batches: %w", err)
	}
	if missing {
		return &completeness.MissingError{
			Kind: completeness.KindBatch, RecordID: b.ID, RecordName: b.Number, Field: b.Field, Action: completeness.ActionInvoicing,
		}
	}
	expired, err := h.stock.HoldsExpiredStock(ctx, cmd.TenantID, cmd.OrderID)
	if err != nil {
		return fmt.Errorf("check held stock expiry: %w", err)
	}
	if expired {
		return order.ErrStockExpired
	}
	return nil
}
