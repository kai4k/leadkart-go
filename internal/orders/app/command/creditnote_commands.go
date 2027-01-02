package command

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/leadkart/leadkart-go/internal/common/memberid"
	"github.com/leadkart/leadkart-go/internal/common/pg"
	"github.com/leadkart/leadkart-go/internal/common/tenancy"
	"github.com/leadkart/leadkart-go/internal/orders/domain/creditnote"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoice"
	"github.com/leadkart/leadkart-go/internal/orders/domain/invoicenumber"
	"github.com/leadkart/leadkart-go/internal/orders/domain/order"
	"github.com/leadkart/leadkart-go/internal/orders/integrationevents"
)

// cancellationNoteReason is the reason a cancellation note carries: a fixed
// prefix, then the cancel reason. The cancel route accepts a reason as long as
// the note's whole limit, so the composed text is clipped to
// [creditnote.MaxReasonChars] characters (runes, the unit of the column CHECK):
// an accepted cancel must always be able to reverse its invoice. The full
// reason stays on the order (orders.cancellation_reason).
func cancellationNoteReason(cancelReason string) string {
	r := []rune("order cancelled: " + cancelReason)
	if len(r) > creditnote.MaxReasonChars {
		r = r[:creditnote.MaxReasonChars]
	}
	return string(r)
}

// ErrGoodsNotDispatched says goods cannot come back before the order left; restocking them would invent stock.
var ErrGoodsNotDispatched = errors.New("orders: the order's goods have not been dispatched")

// MintCreditNoteCommand allocates a gapless credit-note / cancellation-note
// number and mints the CreditNote against an invoice — one UoW tx (number +
// row commit together). Cancellation notes are minted by the order-cancel
// compensation subscriber (pre-delivery); credit notes by post-delivery
// returns (ADR 0063 §4, BRD §A-014).
type MintCreditNoteCommand struct {
	TenantID  tenancy.ID
	InvoiceID invoice.ID
	Kind      string // "credit_note" | "cancellation_note"
	Reason    string
	// Lines are the invoice lines credited, by taxable value; the heads are worked out on the
	// invoice's basis by the sales tax rule (GOR-I6).
	Lines              []creditnote.LineRequest
	IssuedByMembership memberid.ID
	// IssuedByOperatorPersonID is LeadKart's operator person when staff issued, else "": the event then names it
	// instead of the membership.
	IssuedByOperatorPersonID string
}

// MintCreditNoteResult returns the new credit-note ID + display number.
type MintCreditNoteResult struct {
	CreditNoteID  creditnote.ID
	NumberDisplay string
}

// MintCreditNoteHandler runs the credit-note minting flow: a money write under the customer's money lock (P), never
// the order's row lock.
type MintCreditNoteHandler struct {
	uow    pg.UnitOfWork
	money  MoneyLocker
	orders order.Repository
	deps   MintCreditNoteDeps
}

// MintCreditNoteDeps are what [mintCreditNoteInTx] writes with: any money transaction that holds the invoice
// customer's money lock can run the step (the order cancel's settlement, plan 2 Task 10).
type MintCreditNoteDeps struct {
	CreditNotes     creditnote.Repository
	Invoices        invoice.Repository
	Allocator       invoicenumber.Allocator
	Now             func() time.Time
	NewCreditNoteID func() creditnote.ID
	Events          OutboxEnqueuer
}

// NewMintCreditNoteHandler wires the handler. orders answers whose the invoice's order is (unlocked: an order's
// customer never changes).
func NewMintCreditNoteHandler(uow pg.UnitOfWork, money MoneyLocker, orders order.Repository, deps MintCreditNoteDeps) MintCreditNoteHandler {
	if uow == nil || money == nil || orders == nil || deps.CreditNotes == nil || deps.Invoices == nil || deps.Allocator == nil || deps.NewCreditNoteID == nil || deps.Events == nil {
		panic("command: NewMintCreditNoteHandler: every dependency is required")
	}
	if deps.Now == nil {
		panic("NewMintCreditNoteHandler requires a clock")
	}
	return MintCreditNoteHandler{uow: uow, money: money, orders: orders, deps: deps}
}

// Handle mints the credit note atomically. Returns
// [creditnote.ErrCancellationAlreadyExists] when a cancellation note already
// exists for the invoice (idempotent compensation replay), and
// [creditnote.ErrExceedsInvoice] when the notes on the invoice, this one
// included, would pass its grand total. The customer's money lock is taken
// first (the invoice and its order are read unlocked: neither changes whose it
// is), so two concurrent notes on one invoice queue and the second counts the
// first. Lines with returns need a dispatched order ([ErrGoodsNotDispatched]) and ask the stock module, in the same
// transaction, to take the goods back.
func (h MintCreditNoteHandler) Handle(ctx context.Context, cmd MintCreditNoteCommand) (MintCreditNoteResult, error) {
	if err := checkMintKind(cmd.Kind); err != nil {
		return MintCreditNoteResult{}, fmt.Errorf("orders mint_credit_note: %w", err)
	}
	if cmd.TenantID == "" {
		return MintCreditNoteResult{}, errors.New("orders mint_credit_note: tenant id required")
	}
	var result MintCreditNoteResult
	err := h.uow.WithinTx(ctx, pg.TxScopeTenant, func(ctx context.Context) error {
		inv, err := h.deps.Invoices.GetByID(ctx, cmd.TenantID, cmd.InvoiceID)
		if err != nil {
			return fmt.Errorf("load invoice: %w", err)
		}
		o, err := h.orders.GetByID(ctx, cmd.TenantID, inv.OrderID())
		if err != nil {
			return fmt.Errorf("load the invoice's order: %w", err)
		}
		if o.DispatchedAt() == nil && slices.ContainsFunc(cmd.Lines, func(l creditnote.LineRequest) bool { return len(l.Returns) > 0 }) {
			return ErrGoodsNotDispatched
		}
		if err := h.money.LockMoney(ctx, cmd.TenantID, o.CustomerLeadID().String()); err != nil {
			return fmt.Errorf("lock the customer's money: %w", err)
		}
		result, err = mintCreditNoteInTx(ctx, h.deps, cmd, inv)
		return err
	})
	if err != nil {
		return MintCreditNoteResult{}, fmt.Errorf("orders mint_credit_note: %w", err)
	}
	return result, nil
}

// checkMintKind refuses a kind other than a credit note or a cancellation note.
func checkMintKind(kind string) error {
	if k := invoicenumber.Kind(kind); k != invoicenumber.KindCreditNote && k != invoicenumber.KindCancellationNote {
		return fmt.Errorf("kind %q must be credit_note or cancellation_note", kind)
	}
	return nil
}

// mintCreditNoteInTx mints a credit or cancellation note on inv (cmd.InvoiceID, read by the caller: an issued invoice
// never changes, so the read that named the customer to lock is the one the note is priced against) inside the
// transaction on ctx, which holds the invoice customer's money lock: the notes it lists include every one committed
// before the lock, so each line and the whole note are judged against what the invoice still stands for. The number is
// allocated after every check.
func mintCreditNoteInTx(ctx context.Context, d MintCreditNoteDeps, cmd MintCreditNoteCommand, inv *invoice.Invoice) (MintCreditNoteResult, error) {
	if err := checkMintKind(cmd.Kind); err != nil {
		return MintCreditNoteResult{}, err
	}
	existing, err := d.CreditNotes.ListByInvoice(ctx, cmd.TenantID, inv.ID())
	if err != nil {
		return MintCreditNoteResult{}, fmt.Errorf("list notes: %w", err)
	}
	// each line within what it still stands for, in value and by head; then the whole note
	// within what the invoice still stands for
	credit, err := creditnote.Price(inv, existing, cmd.Lines, salesTax)
	if err != nil {
		return MintCreditNoteResult{}, err
	}
	return issueNoteInTx(ctx, d, cmd, inv, existing, credit)
}

// issueNoteInTx issues a note of credit (priced by the caller against existing, the notes on inv read in this
// transaction) under the invoice customer's money lock the caller holds: the whole note within what the invoice still
// stands for, a credit note within the per-invoice count, then the number (after every check) and the row.
func issueNoteInTx(ctx context.Context, d MintCreditNoteDeps, cmd MintCreditNoteCommand, inv *invoice.Invoice, existing []*creditnote.CreditNote,
	credit creditnote.Credit) (MintCreditNoteResult, error) {
	kind := invoicenumber.Kind(cmd.Kind)
	if inv.ID() != cmd.InvoiceID {
		return MintCreditNoteResult{}, fmt.Errorf("credit note for invoice %s priced against invoice %s", cmd.InvoiceID, inv.ID())
	}
	now := d.Now().UTC()
	if err := creditnote.CheckWithinInvoice(inv.GrandTotalPaise(), existing, credit.AmountPaise); err != nil {
		return MintCreditNoteResult{}, err
	}
	if kind == invoicenumber.KindCreditNote {
		if err := creditnote.CheckCreditNoteCount(existing); err != nil {
			return MintCreditNoteResult{}, err
		}
	}
	num, err := d.Allocator.Allocate(ctx, cmd.TenantID, now, kind)
	if err != nil {
		return MintCreditNoteResult{}, fmt.Errorf("allocate number: %w", err)
	}
	cn, err := creditnote.New(creditnote.NewInput{
		ID:                 d.NewCreditNoteID(),
		TenantID:           cmd.TenantID,
		InvoiceID:          cmd.InvoiceID,
		Number:             num,
		Kind:               kind,
		Reason:             cmd.Reason,
		Credit:             credit,
		IssuedAt:           now,
		IssuedByMembership: cmd.IssuedByMembership,
	})
	if err != nil {
		return MintCreditNoteResult{}, fmt.Errorf("construct credit note: %w", err)
	}
	if err := d.CreditNotes.Add(ctx, cn); err != nil {
		return MintCreditNoteResult{}, fmt.Errorf("add credit note: %w", err)
	}
	ev, err := creditNoteIssued(cn, inv.Buyer().LeadID, inv.ID().String(), inv.OrderID().String(), cmd.IssuedByOperatorPersonID)
	if err != nil {
		return MintCreditNoteResult{}, err
	}
	if err := d.Events.EnqueueInTx(ctx, ev); err != nil {
		return MintCreditNoteResult{}, fmt.Errorf("enqueue credit note issued: %w", err)
	}
	if err := enqueueSalesReturn(ctx, d.Events, cn, inv.OrderID().String()); err != nil {
		return MintCreditNoteResult{}, err
	}
	return MintCreditNoteResult{CreditNoteID: cn.ID(), NumberDisplay: num.String()}, nil
}

// enqueueSalesReturn asks the stock module for the goods cn returns; a note without returns asks nothing.
func enqueueSalesReturn(ctx context.Context, events OutboxEnqueuer, cn *creditnote.CreditNote, orderID string) error {
	lines := salesReturnLines(cn)
	if len(lines) == 0 {
		return nil
	}
	tid, err := uuid.Parse(cn.TenantID().String())
	if err != nil {
		return fmt.Errorf("parse the tenant id: %w", err)
	}
	err = events.EnqueueInTx(ctx, integrationevents.SalesReturnRequestedV1{
		TenantIDClaim: tid, CreditNoteID: cn.ID().String(), Number: cn.Number().String(), OrderID: orderID, Lines: lines,
		RequestedByMembershipID: cn.IssuedByMembership().String(), OccurredAtUTC: cn.IssuedAt().UTC(),
	})
	if err != nil {
		return fmt.Errorf("enqueue sales return requested: %w", err)
	}
	return nil
}

// salesReturnLines are the batches cn's goods came back into.
func salesReturnLines(cn *creditnote.CreditNote) []integrationevents.SalesReturnLine {
	var lines []integrationevents.SalesReturnLine
	for _, l := range cn.Lines() {
		for _, r := range l.Returns {
			lines = append(lines, integrationevents.SalesReturnLine{ProductID: l.ProductID, BatchID: r.BatchID, Qty: r.Qty, Condition: string(r.Condition)})
		}
	}
	return lines
}

// creditNoteIssued is the event of a note just issued; a note on an opening bill has no invoice and no order.
func creditNoteIssued(cn *creditnote.CreditNote, leadID, invoiceID, orderID, operatorPersonID string) (integrationevents.CreditNoteIssuedV1, error) {
	tid, err := uuid.Parse(cn.TenantID().String())
	if err != nil {
		return integrationevents.CreditNoteIssuedV1{}, fmt.Errorf("parse the tenant id: %w", err)
	}
	membership := cn.IssuedByMembership().String()
	if operatorPersonID != "" {
		membership = ""
	}
	lines := make([]integrationevents.CreditNoteIssuedLine, 0, len(cn.Lines()))
	for _, l := range cn.Lines() {
		lines = append(lines, integrationevents.CreditNoteIssuedLine{
			Line: l.Line, ProductID: l.ProductID, HSNCode: l.HSN, GSTRateBps: l.GSTRateBps, TaxableValuePaise: l.TaxablePaise,
		})
	}
	return integrationevents.CreditNoteIssuedV1{
		TenantIDClaim: tid, CreditNoteID: cn.ID().String(), InvoiceID: invoiceID, OrderID: orderID,
		CustomerLeadID: leadID, Kind: cn.Kind().String(), Number: cn.Number().String(),
		AmountPaise: cn.AmountPaise(), TaxableValuePaise: cn.TaxablePaise(),
		CGSTPaise: cn.Tax().CGST, SGSTPaise: cn.Tax().SGST, IGSTPaise: cn.Tax().IGST, RoundOffPaise: cn.RoundOffPaise(),
		Lines: lines, IssuedAtUTC: cn.IssuedAt().UTC(),
		IssuedByMembershipID: membership, IssuedByOperatorPersonID: operatorPersonID,
	}, nil
}
