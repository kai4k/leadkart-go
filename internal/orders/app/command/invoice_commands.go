package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/expiry"
	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/domain/quotation"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// InvoiceOrderCommand advances packed → invoiced: it allocates a gapless
// invoice number, mints the Invoice from the order's frozen snapshot, and links
// it back onto the Order — all in ONE UoW tx so the number, the invoice row,
// and the order transition commit (or roll back) together (ADR 0063 §3).
// IssuedByMembership is the order's actor (an operator's synthetic membership
// included); Author is the invoice's issuer pair, stored on the invoice: the
// route's creditAuthor, the auto-invoice's event actor.
type InvoiceOrderCommand struct {
	TenantID           tenancy.ID
	OrderID            order.ID
	IssuedByMembership memberid.ID
	Author             invoice.Issuer
}

// InvoiceOrderResult returns the new invoice ID + its display number.
type InvoiceOrderResult struct {
	InvoiceID     invoice.ID
	NumberDisplay string
}

// InvoicePartiesReader reads what an invoice freezes about its two parties. SellerBlock carries the
// licences valid on day; BuyerBlock joins the transaction on ctx, the others are read before it.
type InvoicePartiesReader interface {
	SellerBlock(ctx context.Context, tenantID tenancy.ID, day time.Time) (invoice.Seller, error)
	BuyerBlock(ctx context.Context, tenantID tenancy.ID, leadID string) (invoice.Buyer, error)
	PrintTerms(ctx context.Context, tenantID tenancy.ID) (invoice.Payment, invoice.Terms, error)
}

// readParties reads both sides as a document dated day freezes them.
func readParties(ctx context.Context, r InvoicePartiesReader, tenantID tenancy.ID, leadID string, day time.Time) (invoice.Parties, error) {
	seller, err := r.SellerBlock(ctx, tenantID, day)
	if err != nil {
		return invoice.Parties{}, fmt.Errorf("read the company: %w", err)
	}
	buyer, err := r.BuyerBlock(ctx, tenantID, leadID)
	if err != nil {
		return invoice.Parties{}, fmt.Errorf("read the customer: %w", err)
	}
	return invoice.Parties{Seller: seller, Buyer: buyer}, nil
}

// InvoiceBatchReader reads the batches an order holds under its current stock reservation, by product.
type InvoiceBatchReader interface {
	CurrentBatches(ctx context.Context, tenantID tenancy.ID, orderID order.ID, reservationRequestID string) (map[string][]quotation.LineBatch, error)
}

// InvoiceOrderHandler runs the invoicing flow.
type InvoiceOrderHandler struct {
	uow          pg.UnitOfWork
	orders       order.Repository
	invoices     invoice.Repository
	events       OutboxEnqueuer
	allocator    invoicenumber.Allocator
	stock        StockExpiryChecker
	heldGaps     HeldStockInvoiceGapReader
	parties      SupplyStatesReader
	terms        InvoiceTermsReader
	blocks       InvoicePartiesReader
	batches      InvoiceBatchReader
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
	// Blocks and Batches are what the invoice freezes besides the order: the parties and the batches.
	Blocks  InvoicePartiesReader
	Batches InvoiceBatchReader
	// Events records orders.invoice_issued.v1 in the issue's transaction: the receivable opens by it.
	Events OutboxEnqueuer
}

// NewInvoiceOrderHandler wires the handler. Every dep is required: the invoice is issued by an event
// that can arrive after the printed month of a held batch has ended, or after the company or the
// customer lost a field invoicing needs, so the guards run here (auto-invoice, the manual route and
// the consignment saga's ensure-invoiced all pass through this handler).
func NewInvoiceOrderHandler(
	uow pg.UnitOfWork, orders order.Repository, invoices invoice.Repository,
	allocator invoicenumber.Allocator, deps InvoiceOrderDeps, now func() time.Time, newInvoiceID func() invoice.ID,
) InvoiceOrderHandler {
	if deps.Stock == nil || deps.HeldGaps == nil || deps.Parties == nil || deps.Terms == nil || deps.Events == nil ||
		deps.Blocks == nil || deps.Batches == nil {
		panic("command: NewInvoiceOrderHandler stock, MRP, parties, invoice terms and the outbox required")
	}
	if now == nil {
		panic("NewInvoiceOrderHandler requires a clock")
	}
	return InvoiceOrderHandler{
		uow: uow, orders: orders, invoices: invoices, events: deps.Events, allocator: allocator, stock: deps.Stock, heldGaps: deps.HeldGaps,
		parties: deps.Parties, terms: deps.Terms, blocks: deps.Blocks, batches: deps.Batches, now: now, newInvoiceID: newInvoiceID,
	}
}

// parties are what [InvoiceOrderHandler.check] read for the invoice.
type parties struct {
	buyer invoice.Buyer
	items []quotation.LineItem
}

// Handle mints the invoice + attaches it, atomically. Before it does, in this order: the company has
// its GSTIN and state, the buyer its state, every held batch an MRP (each a [*completeness.MissingError]
// of invoicing, then a drug licence of the company valid on the business day), and no held batch is past its
// printed expiry ([order.ErrStockExpired]). The issue takes the order's
// lock only (O, then the invoice number counter): the receivable is opened by orders.invoice_issued.v1, recorded here,
// in a money transaction under the customer's money lock ([OpenInvoiceReceivableHandler]).
func (h InvoiceOrderHandler) Handle(ctx context.Context, cmd InvoiceOrderCommand) (InvoiceOrderResult, error) {
	if cmd.TenantID == "" {
		return InvoiceOrderResult{}, errors.New("orders invoice_order: tenant id required")
	}
	// An order whose stock is not held is refused before any other module is asked; check repeats it under the lock.
	// Pack already requires held stock, so this is defence in depth: a packed order without it is never billed.
	current, err := h.orders.GetByID(ctx, cmd.TenantID, cmd.OrderID)
	if err != nil {
		return InvoiceOrderResult{}, fmt.Errorf("orders invoice_order: %w", err)
	}
	if current.State() == order.StatePacked && current.StockState() != order.StockHeld {
		return InvoiceOrderResult{}, fmt.Errorf("orders invoice_order: %w", order.ErrStockNotHeld)
	}
	// Identity reads on a connection of its own: asked before the transaction takes one.
	seller, err := h.parties.Seller(ctx, cmd.TenantID)
	if err != nil {
		return InvoiceOrderResult{}, fmt.Errorf("orders invoice_order: read the company: %w", err)
	}
	// The due date and the licences are of the invoice's business date.
	termsDays, offset, err := h.terms.InvoiceTerms(ctx, cmd.TenantID)
	if err != nil {
		return InvoiceOrderResult{}, fmt.Errorf("orders invoice_order: read invoice terms: %w", err)
	}
	sellerBlock, err := h.blocks.SellerBlock(ctx, cmd.TenantID, expiry.BusinessDay(h.now(), offset))
	if err != nil {
		return InvoiceOrderResult{}, fmt.Errorf("orders invoice_order: read the seller: %w", err)
	}
	payment, terms, err := h.blocks.PrintTerms(ctx, cmd.TenantID)
	if err != nil {
		return InvoiceOrderResult{}, fmt.Errorf("orders invoice_order: read the print settings: %w", err)
	}
	var result InvoiceOrderResult
	err = h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		now := h.now().UTC()
		return h.orders.UpdateByID(ctx, cmd.TenantID, cmd.OrderID, func(o *order.Order) (bool, error) {
			// An order with no invoice that is not packed was sent back to quotation (or cancelled) after the pack that
			// asked for this invoice: nothing is issued. An invoiced order goes on to the one-invoice-per-order key, which
			// answers invoice.ErrAlreadyExistsForOrder.
			if o.InvoiceID() == "" && o.State() != order.StatePacked {
				return false, fmt.Errorf("%w: the order is %s", order.ErrNotPacked, o.State())
			}
			read, err := h.check(ctx, cmd, seller, sellerBlock, o)
			if err != nil {
				return false, err
			}
			num, err := h.allocator.Allocate(ctx, cmd.TenantID, now, invoicenumber.KindInvoice)
			if err != nil {
				return false, fmt.Errorf("allocate number: %w", err)
			}
			// The due date is written once, here: the invoice's business date plus the credit terms the
			// order was confirmed under (its own, the customer's, or the company default). A later change
			// of terms never rewrites it.
			days := termsDays
			if t := o.CreditTermsDays(); t != nil {
				days = *t
			}
			inv, err := invoice.New(invoice.NewInput{
				TermsDays: days,
				DueOn:     expiry.BusinessDay(now, offset).AddDate(0, 0, days),
				ID:        h.newInvoiceID(),
				TenantID:  cmd.TenantID,
				OrderID:   o.ID(),
				Buyer:     read.buyer,
				Seller:    sellerBlock,
				Payment:   payment,
				Terms:     terms,
				Number:    num,
				LineItems: read.items,
				TaxBasis:  o.TaxBasis(),
				Totals:    o.Totals(),
				TaxRule:   salesTax, // the invoice checks the order's figures and builds its per-HSN summary
				IssuedAt:  now,
				Issuer:    cmd.Author,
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
			issued, err := invoiceIssued(inv, o)
			if err != nil {
				return false, err
			}
			if err := h.events.EnqueueInTx(ctx, issued); err != nil {
				return false, fmt.Errorf("record the issued invoice: %w", err)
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
func (h InvoiceOrderHandler) check(ctx context.Context, cmd InvoiceOrderCommand, seller quotation.Seller, block invoice.Seller, o *order.Order) (parties, error) {
	if o.State() == order.StatePacked && o.StockState() != order.StockHeld {
		return parties{}, order.ErrStockNotHeld
	}
	buyer, err := h.parties.Buyer(ctx, cmd.TenantID, string(o.CustomerLeadID()))
	if err != nil {
		return parties{}, fmt.Errorf("read the customer: %w", err)
	}
	if err := quotation.CheckInvoiceParties(seller, buyer); err != nil {
		return parties{}, err
	}
	if err := o.TaxBasis().CheckStates(seller, buyer); err != nil {
		return parties{}, err
	}
	if len(block.Licences) == 0 {
		return parties{}, &completeness.MissingError{
			Kind: completeness.KindCompany, RecordID: cmd.TenantID.String(), RecordName: block.LegalName,
			Field: "drug_licence", Action: completeness.ActionInvoicing,
		}
	}
	b, missing, err := h.heldGaps.HeldBatchMissingForInvoice(ctx, cmd.TenantID, cmd.OrderID)
	if err != nil {
		return parties{}, fmt.Errorf("check the held batches: %w", err)
	}
	if missing {
		return parties{}, &completeness.MissingError{
			Kind: completeness.KindBatch, RecordID: b.ID, RecordName: b.Number, Field: b.Field, Action: completeness.ActionInvoicing,
		}
	}
	expired, err := h.stock.HoldsUnsellableStock(ctx, cmd.TenantID, cmd.OrderID)
	if err != nil {
		return parties{}, fmt.Errorf("check held stock expiry: %w", err)
	}
	if expired {
		return parties{}, order.ErrStockExpired
	}
	full, err := h.blocks.BuyerBlock(ctx, cmd.TenantID, string(o.CustomerLeadID()))
	if err != nil {
		return parties{}, fmt.Errorf("read the customer: %w", err)
	}
	held, err := h.batches.CurrentBatches(ctx, cmd.TenantID, o.ID(), o.ReservationRequestID())
	if err != nil {
		return parties{}, fmt.Errorf("read the held batches: %w", err)
	}
	// A held order whose allocations do not add up is a fault of ours: invoice.ErrInvalid is unmapped, so it answers 500.
	items, err := invoice.AssignBatches(o.ConfirmedItems(), held)
	if err != nil {
		return parties{}, fmt.Errorf("order %s: %w", o.ID(), err)
	}
	return parties{buyer: full, items: items}, nil
}

// invoiceIssued is the orders.invoice_issued.v1 of an invoice just issued for o.
func invoiceIssued(inv *invoice.Invoice, o *order.Order) (integrationevents.InvoiceIssuedV1, error) {
	tid, err := uuid.Parse(inv.TenantID().String())
	if err != nil {
		return integrationevents.InvoiceIssuedV1{}, fmt.Errorf("parse the tenant id: %w", err)
	}
	issuer := inv.Issuer()
	return integrationevents.InvoiceIssuedV1{
		TenantIDClaim: tid, InvoiceID: inv.ID().String(), OrderID: o.ID().String(),
		CustomerLeadID: o.CustomerLeadID().String(), Number: inv.Number().String(), GrandTotalPaise: inv.GrandTotalPaise(),
		IssuedAtUTC: inv.IssuedAt().UTC(), IssuedByMembershipID: issuer.MembershipID.String(), IssuedByOperatorPersonID: issuer.OperatorPersonID,
		EwayValuePaise: inv.EwayValuePaise(), TaxablePaise: inv.SubtotalPaise(),
	}, nil
}
